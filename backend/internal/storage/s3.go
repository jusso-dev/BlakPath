// Package storage provides S3-compatible object storage operations and
// ClamAV stream scanning for BlakPath.
//
// Evidence uploads land in the quarantine bucket, are malware scanned via
// clamd, and only clean objects are promoted to the evidence bucket. Every
// tenant object key is namespaced by organisation ID (`orgID/...`) and every
// tenant-scoped operation fails closed unless an active tenant KMS key is
// confirmed via TenantKeyChecker.
package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

const (
	// PresignTTL is the short lifetime for presigned upload and download URLs.
	PresignTTL = 300 * time.Second

	// LifecycleTagKey is the S3 object tag key used by bucket lifecycle rules.
	LifecycleTagKey = "blakpath-lifecycle"

	versionDeleteLimit  = 1000
	versionDeletePasses = 10
	defaultHealthTime   = 2 * time.Second
)

var (
	// ErrInvalidObjectKey indicates an empty, unsafe, or traversal key segment.
	ErrInvalidObjectKey = errors.New("unsafe object key segment")
	// ErrKeyNotOwned indicates an object key outside the active tenant's prefix.
	ErrKeyNotOwned = errors.New("object key is not namespaced to the active organisation")
	// ErrTenantKeyCheckerRequired indicates no TenantKeyChecker was configured.
	ErrTenantKeyCheckerRequired = errors.New("tenant key checker is required")
	// ErrInvalidKeyARN indicates a malformed KMS CMK ARN.
	ErrInvalidKeyARN = errors.New("KMS key ARN is not a valid CMK or external key store key ARN")

	keySegmentRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	keyARNRe     = regexp.MustCompile(`^arn:aws:kms:([a-z0-9-]+):(\d{12}):key/[A-Za-z0-9-]+$`)
	safeFileRe   = regexp.MustCompile(`[^A-Za-z0-9._-]`)
)

// S3Config holds configuration for connecting to AWS S3 or a local MinIO endpoint.
type S3Config struct {
	Region           string
	Endpoint         string
	ForcePathStyle   bool
	AccessKeyID      string
	SecretAccessKey  string
	QuarantineBucket string
	EvidenceBucket   string
	// KMSKeyID is the platform default CMK used for non-tenant writes in production.
	KMSKeyID   string
	Production bool
}

// TenantKeyChecker enforces fail-closed tenant key custody before any
// tenant-scoped object operation proceeds.
type TenantKeyChecker interface {
	RequireActiveKey(ctx context.Context, orgID string) (kmsKeyArn string, err error)
}

// TenantKeyCheckerFunc adapts a function to TenantKeyChecker.
type TenantKeyCheckerFunc func(ctx context.Context, orgID string) (string, error)

// RequireActiveKey invokes f.
func (f TenantKeyCheckerFunc) RequireActiveKey(ctx context.Context, orgID string) (string, error) {
	return f(ctx, orgID)
}

// s3API is the narrow S3 client surface used by S3Client (mockable in tests).
type s3API interface {
	PutObject(ctx context.Context, params *s3.PutObjectInput, optFns ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	GetObject(ctx context.Context, params *s3.GetObjectInput, optFns ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	HeadObject(ctx context.Context, params *s3.HeadObjectInput, optFns ...func(*s3.Options)) (*s3.HeadObjectOutput, error)
	CopyObject(ctx context.Context, params *s3.CopyObjectInput, optFns ...func(*s3.Options)) (*s3.CopyObjectOutput, error)
	DeleteObject(ctx context.Context, params *s3.DeleteObjectInput, optFns ...func(*s3.Options)) (*s3.DeleteObjectOutput, error)
	DeleteObjects(ctx context.Context, params *s3.DeleteObjectsInput, optFns ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error)
	ListObjectVersions(ctx context.Context, params *s3.ListObjectVersionsInput, optFns ...func(*s3.Options)) (*s3.ListObjectVersionsOutput, error)
	HeadBucket(ctx context.Context, params *s3.HeadBucketInput, optFns ...func(*s3.Options)) (*s3.HeadBucketOutput, error)
}

// s3PresignAPI is the narrow presigner surface used by S3Client.
type s3PresignAPI interface {
	PresignPutObject(ctx context.Context, params *s3.PutObjectInput, optFns ...func(*s3.PresignOptions)) (*v4.PresignedHTTPRequest, error)
	PresignGetObject(ctx context.Context, params *s3.GetObjectInput, optFns ...func(*s3.PresignOptions)) (*v4.PresignedHTTPRequest, error)
}

// S3Client wraps the AWS SDK v2 S3 client with tenant key isolation, SSE-KMS
// enforcement, and safe presigning.
type S3Client struct {
	api       s3API
	presigner s3PresignAPI
	cfg       S3Config
	keys      TenantKeyChecker
}

// NewS3Client constructs an S3Client from cfg and a fail-closed TenantKeyChecker.
func NewS3Client(ctx context.Context, cfg S3Config, keys TenantKeyChecker) (*S3Client, error) {
	region := cfg.Region
	if region == "" {
		region = "ap-southeast-2"
	}

	var loadOpts []func(*awsconfig.LoadOptions) error
	loadOpts = append(loadOpts, awsconfig.WithRegion(region))
	if cfg.AccessKeyID != "" && cfg.SecretAccessKey != "" {
		loadOpts = append(loadOpts, awsconfig.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretAccessKey, ""),
		))
	}

	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, loadOpts...)
	if err != nil {
		return nil, fmt.Errorf("load aws config: %w", err)
	}

	client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		if cfg.Endpoint != "" {
			o.BaseEndpoint = aws.String(cfg.Endpoint)
			o.UsePathStyle = true
		}
		if cfg.ForcePathStyle {
			o.UsePathStyle = true
		}
	})

	return &S3Client{
		api:       client,
		presigner: s3.NewPresignClient(client),
		cfg:       cfg,
		keys:      keys,
	}, nil
}

// QuarantineBucket returns the configured quarantine bucket name.
func (c *S3Client) QuarantineBucket() string { return c.cfg.QuarantineBucket }

// EvidenceBucket returns the configured evidence bucket name.
func (c *S3Client) EvidenceBucket() string { return c.cfg.EvidenceBucket }

// ObjectKey builds a tenant-namespaced object key (`orgID/part1/part2/...`).
// Every segment is validated against ^[A-Za-z0-9._-]+$ and `.` / `..` are rejected.
func ObjectKey(orgID string, parts ...string) (string, error) {
	if orgID == "" {
		return "", fmt.Errorf("%w: organisationId is required", ErrInvalidObjectKey)
	}
	segments := make([]string, 0, 1+len(parts))
	segments = append(segments, orgID)
	segments = append(segments, parts...)
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." || !keySegmentRe.MatchString(seg) {
			return "", fmt.Errorf("%w: %q", ErrInvalidObjectKey, seg)
		}
	}
	return strings.Join(segments, "/"), nil
}

// AssertOwnedKey verifies that key is strictly within orgID's namespace and
// contains no empty or path-traversal segments.
func AssertOwnedKey(orgID, key string) error {
	if orgID == "" || orgID == "." || orgID == ".." || !keySegmentRe.MatchString(orgID) {
		return fmt.Errorf("%w: invalid organisationId", ErrKeyNotOwned)
	}
	if !strings.HasPrefix(key, orgID+"/") {
		return ErrKeyNotOwned
	}
	rest := strings.Split(key[len(orgID)+1:], "/")
	if len(rest) == 0 {
		return ErrKeyNotOwned
	}
	for _, seg := range rest {
		if seg == "" || seg == "." || seg == ".." {
			return ErrKeyNotOwned
		}
	}
	return nil
}

// ParseKeyARN validates a KMS CMK or external key store ARN and extracts its
// region and 12-digit AWS account ID.
func ParseKeyARN(arn string) (region, accountID string, err error) {
	m := keyARNRe.FindStringSubmatch(arn)
	if m == nil {
		return "", "", ErrInvalidKeyARN
	}
	return m[1], m[2], nil
}

// LifecycleTagging returns the x-amz-tagging header value for a lifecycle class (e.g. "export").
func LifecycleTagging(lifecycle string) string {
	v := url.Values{}
	v.Set(LifecycleTagKey, lifecycle)
	return v.Encode()
}

// TenantKeyARNFromHead returns the KMS key ARN reported by HeadObject when
// ServerSideEncryption is aws:kms, or "" otherwise.
func TenantKeyARNFromHead(head *HeadObjectResult) string {
	if head == nil || head.ServerSideEncryption != string(types.ServerSideEncryptionAwsKms) {
		return ""
	}
	return head.SSEKMSKeyID
}

// IsMissingObject reports whether err represents S3 NotFound / NoSuchKey / HTTP 404.
func IsMissingObject(err error) bool {
	if err == nil {
		return false
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		code := apiErr.ErrorCode()
		if code == "NotFound" || code == "NoSuchKey" || code == "404" {
			return true
		}
	}
	var respErr *smithyhttp.ResponseError
	if errors.As(err, &respErr) && respErr.HTTPStatusCode() == http.StatusNotFound {
		return true
	}
	return false
}

func (c *S3Client) tenantSSEEnabled() bool {
	return c.cfg.Endpoint == ""
}

func (c *S3Client) requireTenantKey(ctx context.Context, orgID string) (string, error) {
	if c.keys == nil {
		return "", ErrTenantKeyCheckerRequired
	}
	arn, err := c.keys.RequireActiveKey(ctx, orgID)
	if err != nil {
		return "", err
	}
	if arn == "" {
		return "", ErrInvalidKeyARN
	}
	return arn, nil
}

func (c *S3Client) applyTenantSSE(kmsKeyARN string) (types.ServerSideEncryption, *string, *bool, error) {
	if !c.tenantSSEEnabled() {
		return "", nil, nil, nil
	}
	if _, _, err := ParseKeyARN(kmsKeyARN); err != nil {
		return "", nil, nil, err
	}
	return types.ServerSideEncryptionAwsKms, aws.String(kmsKeyARN), aws.Bool(false), nil
}

func (c *S3Client) applyPlatformSSE() (types.ServerSideEncryption, *string, error) {
	if c.cfg.Endpoint != "" {
		return "", nil, nil
	}
	if !c.cfg.Production {
		return types.ServerSideEncryptionAes256, nil, nil
	}
	if c.cfg.KMSKeyID == "" {
		return "", nil, errors.New("S3_KMS_KEY_ID is required for production object writes")
	}
	return types.ServerSideEncryptionAwsKms, aws.String(c.cfg.KMSKeyID), nil
}

// PresignUploadParams configures a presigned PUT into the quarantine bucket.
type PresignUploadParams struct {
	OrgID         string
	Key           string
	ContentType   string
	ContentLength int64
}

// PresignedUpload contains the presigned PUT URL and exact headers the client
// must include on the upload request.
type PresignedUpload struct {
	URL       string
	Headers   map[string]string
	Bucket    string
	Key       string
	ExpiresIn int
}

// PresignUpload generates a 300-second presigned PUT URL into the quarantine
// bucket, signing Content-Type and Content-Length and applying tenant SSE-KMS
// headers when targeting AWS S3 (S3_ENDPOINT == "").
func (c *S3Client) PresignUpload(ctx context.Context, params PresignUploadParams) (*PresignedUpload, error) {
	if err := AssertOwnedKey(params.OrgID, params.Key); err != nil {
		return nil, err
	}
	kmsKeyARN, err := c.requireTenantKey(ctx, params.OrgID)
	if err != nil {
		return nil, err
	}

	input := &s3.PutObjectInput{
		Bucket:        aws.String(c.cfg.QuarantineBucket),
		Key:           aws.String(params.Key),
		ContentType:   aws.String(params.ContentType),
		ContentLength: aws.Int64(params.ContentLength),
	}

	headers := map[string]string{
		"Content-Type": params.ContentType,
	}

	if c.tenantSSEEnabled() {
		sse, keyID, bucketKey, err := c.applyTenantSSE(kmsKeyARN)
		if err != nil {
			return nil, err
		}
		input.ServerSideEncryption = sse
		input.SSEKMSKeyId = keyID
		input.BucketKeyEnabled = bucketKey
		headers["x-amz-server-side-encryption"] = string(sse)
		headers["x-amz-server-side-encryption-aws-kms-key-id"] = kmsKeyARN
		headers["x-amz-server-side-encryption-bucket-key-enabled"] = "false"
	}

	req, err := c.presigner.PresignPutObject(ctx, input, func(o *s3.PresignOptions) {
		o.Expires = PresignTTL
	})
	if err != nil {
		return nil, fmt.Errorf("presign put object: %w", err)
	}

	return &PresignedUpload{
		URL:       req.URL,
		Headers:   headers,
		Bucket:    c.cfg.QuarantineBucket,
		Key:       params.Key,
		ExpiresIn: int(PresignTTL.Seconds()),
	}, nil
}

// PresignDownloadParams configures a presigned GET from the evidence bucket.
type PresignDownloadParams struct {
	OrgID    string
	Key      string
	FileName string
	// Disposition defaults to "attachment". Set to "inline" only for draft
	// certificate PDF previews; sets ResponseContentType to application/pdf.
	Disposition string
}

// PresignedDownload holds a short-lived download URL and its TTL in seconds.
type PresignedDownload struct {
	URL       string
	ExpiresIn int
}

func sanitizeDownloadFilename(name string) string {
	clean := safeFileRe.ReplaceAllString(name, "_")
	if len(clean) > 200 {
		clean = clean[:200]
	}
	if clean == "" {
		return "evidence"
	}
	return clean
}

// PresignDownload generates a 300-second presigned GET URL from the evidence
// bucket with sanitised Content-Disposition and Cache-Control: no-store.
func (c *S3Client) PresignDownload(ctx context.Context, params PresignDownloadParams) (*PresignedDownload, error) {
	if err := AssertOwnedKey(params.OrgID, params.Key); err != nil {
		return nil, err
	}
	if _, err := c.requireTenantKey(ctx, params.OrgID); err != nil {
		return nil, err
	}

	safeName := sanitizeDownloadFilename(params.FileName)
	disposition := params.Disposition
	if disposition == "" {
		disposition = "attachment"
	}
	if disposition != "attachment" && disposition != "inline" {
		return nil, fmt.Errorf("invalid disposition: %q", disposition)
	}

	input := &s3.GetObjectInput{
		Bucket:                     aws.String(c.cfg.EvidenceBucket),
		Key:                        aws.String(params.Key),
		ResponseContentDisposition: aws.String(fmt.Sprintf(`%s; filename="%s"`, disposition, safeName)),
		ResponseCacheControl:       aws.String("no-store"),
	}
	if disposition == "inline" {
		input.ResponseContentType = aws.String("application/pdf")
	}

	req, err := c.presigner.PresignGetObject(ctx, input, func(o *s3.PresignOptions) {
		o.Expires = PresignTTL
	})
	if err != nil {
		return nil, fmt.Errorf("presign get object: %w", err)
	}

	return &PresignedDownload{
		URL:       req.URL,
		ExpiresIn: int(PresignTTL.Seconds()),
	}, nil
}

// PutObjectParams configures a direct byte upload to S3.
type PutObjectParams struct {
	Bucket      string
	Key         string
	Body        []byte
	ContentType string
	// OrgID is required for tenant-scoped writes; when set, key ownership and
	// tenant CMK status are enforced fail-closed.
	OrgID     string
	Lifecycle string
}

// PutObjectBytes uploads body directly to S3 with appropriate SSE settings.
func (c *S3Client) PutObjectBytes(ctx context.Context, params PutObjectParams) error {
	input := &s3.PutObjectInput{
		Bucket:        aws.String(params.Bucket),
		Key:           aws.String(params.Key),
		Body:          bytes.NewReader(params.Body),
		ContentType:   aws.String(params.ContentType),
		ContentLength: aws.Int64(int64(len(params.Body))),
	}
	if params.Lifecycle != "" {
		input.Tagging = aws.String(LifecycleTagging(params.Lifecycle))
	}

	if params.OrgID != "" {
		if err := AssertOwnedKey(params.OrgID, params.Key); err != nil {
			return err
		}
		kmsKeyARN, err := c.requireTenantKey(ctx, params.OrgID)
		if err != nil {
			return err
		}
		sse, keyID, bucketKey, err := c.applyTenantSSE(kmsKeyARN)
		if err != nil {
			return err
		}
		input.ServerSideEncryption = sse
		input.SSEKMSKeyId = keyID
		input.BucketKeyEnabled = bucketKey
	} else {
		sse, keyID, err := c.applyPlatformSSE()
		if err != nil {
			return err
		}
		input.ServerSideEncryption = sse
		input.SSEKMSKeyId = keyID
	}

	if _, err := c.api.PutObject(ctx, input); err != nil {
		return fmt.Errorf("put object %s/%s: %w", params.Bucket, params.Key, err)
	}
	return nil
}

// GetObjectParams configures reading an object from S3.
type GetObjectParams struct {
	Bucket  string
	Key     string
	OrgID   string
	IfMatch string
}

// GetObjectStream opens an object's body stream. Callers must close the returned reader.
func (c *S3Client) GetObjectStream(ctx context.Context, params GetObjectParams) (io.ReadCloser, error) {
	if params.OrgID != "" {
		if err := AssertOwnedKey(params.OrgID, params.Key); err != nil {
			return nil, err
		}
		if _, err := c.requireTenantKey(ctx, params.OrgID); err != nil {
			return nil, err
		}
	}
	input := &s3.GetObjectInput{
		Bucket: aws.String(params.Bucket),
		Key:    aws.String(params.Key),
	}
	if params.IfMatch != "" {
		input.IfMatch = aws.String(params.IfMatch)
	}
	out, err := c.api.GetObject(ctx, input)
	if err != nil {
		return nil, err
	}
	if out.Body == nil {
		return nil, errors.New("object has no body")
	}
	return out.Body, nil
}

// GetObjectBytes reads an entire object into memory. Prefer GetObjectStream for
// large evidence files.
func (c *S3Client) GetObjectBytes(ctx context.Context, params GetObjectParams) ([]byte, error) {
	body, err := c.GetObjectStream(ctx, params)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return io.ReadAll(body)
}

// HeadObjectParams configures a metadata-only HEAD request.
type HeadObjectParams struct {
	Bucket string
	Key    string
	OrgID  string
}

// HeadObjectResult captures object metadata returned by S3 HeadObject.
type HeadObjectResult struct {
	ContentLength        int64
	ContentType          string
	ETag                 string
	ServerSideEncryption string
	SSEKMSKeyID          string
	BucketKeyEnabled     *bool
}

// HeadObject fetches object metadata without downloading the body.
func (c *S3Client) HeadObject(ctx context.Context, params HeadObjectParams) (*HeadObjectResult, error) {
	if params.OrgID != "" {
		if err := AssertOwnedKey(params.OrgID, params.Key); err != nil {
			return nil, err
		}
		if _, err := c.requireTenantKey(ctx, params.OrgID); err != nil {
			return nil, err
		}
	}
	out, err := c.api.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(params.Bucket),
		Key:    aws.String(params.Key),
	})
	if err != nil {
		return nil, err
	}
	return &HeadObjectResult{
		ContentLength:        aws.ToInt64(out.ContentLength),
		ContentType:          aws.ToString(out.ContentType),
		ETag:                 aws.ToString(out.ETag),
		ServerSideEncryption: string(out.ServerSideEncryption),
		SSEKMSKeyID:          aws.ToString(out.SSEKMSKeyId),
		BucketKeyEnabled:     out.BucketKeyEnabled,
	}, nil
}

// MoveToEvidenceParams configures promoting a scanned-clean object from
// quarantine to evidence.
type MoveToEvidenceParams struct {
	OrgID       string
	Key         string
	ContentType string
	IfMatch     string
}

// MoveQuarantineToEvidence copies a verified, clean object from the quarantine
// bucket to the evidence bucket pinned by CopySourceIfMatch, replacing
// Content-Type with the sniffed value and re-applying tenant SSE-KMS, then
// deletes the quarantine copy.
func (c *S3Client) MoveQuarantineToEvidence(ctx context.Context, params MoveToEvidenceParams) (bucket, key string, err error) {
	if err := AssertOwnedKey(params.OrgID, params.Key); err != nil {
		return "", "", err
	}
	kmsKeyARN, err := c.requireTenantKey(ctx, params.OrgID)
	if err != nil {
		return "", "", err
	}

	copyInput := &s3.CopyObjectInput{
		Bucket:            aws.String(c.cfg.EvidenceBucket),
		Key:               aws.String(params.Key),
		CopySource:        aws.String(fmt.Sprintf("/%s/%s", c.cfg.QuarantineBucket, params.Key)),
		CopySourceIfMatch: aws.String(params.IfMatch),
		ContentType:       aws.String(params.ContentType),
		MetadataDirective: types.MetadataDirectiveReplace,
	}
	if c.tenantSSEEnabled() {
		sse, keyID, bucketKey, err := c.applyTenantSSE(kmsKeyARN)
		if err != nil {
			return "", "", err
		}
		copyInput.ServerSideEncryption = sse
		copyInput.SSEKMSKeyId = keyID
		copyInput.BucketKeyEnabled = bucketKey
	}

	if _, err := c.api.CopyObject(ctx, copyInput); err != nil {
		return "", "", fmt.Errorf("copy quarantine to evidence: %w", err)
	}
	if _, err := c.api.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(c.cfg.QuarantineBucket),
		Key:    aws.String(params.Key),
	}); err != nil {
		return "", "", fmt.Errorf("delete quarantine object after copy: %w", err)
	}
	return c.cfg.EvidenceBucket, params.Key, nil
}

// DeleteObject removes a single object from bucket.
func (c *S3Client) DeleteObject(ctx context.Context, bucket, key string) error {
	_, err := c.api.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	})
	return err
}

// DeleteAllObjectVersions deletes every stored version and delete marker for
// an exact object key. A missing key is treated as success.
func (c *S3Client) DeleteAllObjectVersions(ctx context.Context, bucket, key string) error {
	if key == "" {
		return errors.New("DeleteAllObjectVersions requires a key")
	}

	for pass := 0; pass < versionDeletePasses; pass++ {
		versionIDs, err := c.listVersionIDs(ctx, bucket, key)
		if err != nil {
			return err
		}
		if len(versionIDs) == 0 {
			return nil
		}
		for offset := 0; offset < len(versionIDs); offset += versionDeleteLimit {
			end := offset + versionDeleteLimit
			if end > len(versionIDs) {
				end = len(versionIDs)
			}
			chunk := versionIDs[offset:end]
			objs := make([]types.ObjectIdentifier, len(chunk))
			for i, vid := range chunk {
				objs[i] = types.ObjectIdentifier{
					Key:       aws.String(key),
					VersionId: aws.String(vid),
				}
			}
			out, err := c.api.DeleteObjects(ctx, &s3.DeleteObjectsInput{
				Bucket: aws.String(bucket),
				Delete: &types.Delete{
					Objects: objs,
					Quiet:   aws.Bool(false),
				},
			})
			if err != nil {
				return err
			}
			if len(out.Errors) > 0 {
				msg := aws.ToString(out.Errors[0].Message)
				if msg == "" {
					msg = "delete failed"
				}
				return fmt.Errorf("failed to delete %d object version(s) for %s: %s", len(out.Errors), key, msg)
			}
		}
	}

	remaining, err := c.listVersionIDs(ctx, bucket, key)
	if err != nil {
		return err
	}
	if len(remaining) > 0 {
		return fmt.Errorf("object versions remain for %s", key)
	}
	return nil
}

func (c *S3Client) listVersionIDs(ctx context.Context, bucket, key string) ([]string, error) {
	var ids []string
	var keyMarker, versionIDMarker *string

	for {
		out, err := c.api.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{
			Bucket:          aws.String(bucket),
			Prefix:          aws.String(key),
			KeyMarker:       keyMarker,
			VersionIdMarker: versionIDMarker,
		})
		if err != nil {
			return nil, err
		}
		for _, v := range out.Versions {
			if aws.ToString(v.Key) == key && aws.ToString(v.VersionId) != "" {
				ids = append(ids, aws.ToString(v.VersionId))
			}
		}
		for _, dm := range out.DeleteMarkers {
			if aws.ToString(dm.Key) == key && aws.ToString(dm.VersionId) != "" {
				ids = append(ids, aws.ToString(dm.VersionId))
			}
		}
		if !aws.ToBool(out.IsTruncated) || out.NextKeyMarker == nil {
			break
		}
		keyMarker = out.NextKeyMarker
		versionIDMarker = out.NextVersionIdMarker
	}
	return ids, nil
}

// CheckHealth verifies reachability of the evidence bucket via HeadBucket.
func (c *S3Client) CheckHealth(ctx context.Context) error {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultHealthTime)
		defer cancel()
	}
	_, err := c.api.HeadBucket(ctx, &s3.HeadBucketInput{
		Bucket: aws.String(c.cfg.EvidenceBucket),
	})
	return err
}
