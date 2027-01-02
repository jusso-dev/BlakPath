package storage

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

const testKeyARN = "arn:aws:kms:ap-southeast-2:111111111111:key/aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"

func activeKeyChecker(ctx context.Context, orgID string) (string, error) {
	return testKeyARN, nil
}

func TestObjectKey(t *testing.T) {
	key, err := ObjectKey("org-1", "applications", "app-1", "evidence", "ev_1.pdf")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if key != "org-1/applications/app-1/evidence/ev_1.pdf" {
		t.Fatalf("got %q", key)
	}

	badCases := [][]string{
		{""},
		{"org-1", ""},
		{"org-1", "."},
		{"org-1", ".."},
		{"..", "file"},
		{".", "file"},
		{"org-1", "a/b"},
		{"org-1", "bad space"},
		{"org-1", "semi;colon"},
	}
	for _, tc := range badCases {
		org := tc[0]
		parts := tc[1:]
		if _, err := ObjectKey(org, parts...); !errors.Is(err, ErrInvalidObjectKey) {
			t.Fatalf("ObjectKey(%q, %v) expected ErrInvalidObjectKey, got %v", org, parts, err)
		}
	}
}

func TestAssertOwnedKey(t *testing.T) {
	if err := AssertOwnedKey("org-1", "org-1/applications/app-1/ev-1"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	bad := [][2]string{
		{"org-1", "org-2/applications/app-1/ev-1"},
		{"org-1", "org-10/applications/app-1/ev-1"},
		{"org-1", "org-1/../org-2/ev-1"},
		{"org-1", "org-1/./ev-1"},
		{"org-1", "org-1/"},
		{"", "org-1/ev-1"},
	}
	for _, tc := range bad {
		if err := AssertOwnedKey(tc[0], tc[1]); !errors.Is(err, ErrKeyNotOwned) {
			t.Fatalf("AssertOwnedKey(%q, %q) expected ErrKeyNotOwned, got %v", tc[0], tc[1], err)
		}
	}
}

func TestPresignUploadLocalAndAWS(t *testing.T) {
	ctx := context.Background()

	// Local MinIO endpoint: path-style, Content-Type & Content-Length signed, no KMS headers.
	localClient, err := NewS3Client(ctx, S3Config{
		Region:           "ap-southeast-2",
		Endpoint:         "http://minio.test:9000",
		AccessKeyID:      "test-access-key",
		SecretAccessKey:  "test-secret-key",
		QuarantineBucket: "blakpath-quarantine",
		EvidenceBucket:   "blakpath-evidence",
	}, TenantKeyCheckerFunc(activeKeyChecker))
	if err != nil {
		t.Fatalf("NewS3Client local: %v", err)
	}

	up, err := localClient.PresignUpload(ctx, PresignUploadParams{
		OrgID:         "org-1",
		Key:           "org-1/applications/app-1/evidence/ev-1",
		ContentType:   "image/heic",
		ContentLength: 2048,
	})
	if err != nil {
		t.Fatalf("PresignUpload local: %v", err)
	}
	if up.ExpiresIn != 300 || up.Bucket != "blakpath-quarantine" {
		t.Fatalf("unexpected upload meta: %+v", up)
	}
	parsedURL, err := url.Parse(up.URL)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	if !strings.HasPrefix(parsedURL.Path, "/blakpath-quarantine/org-1/") {
		t.Fatalf("expected path-style URL, got path %q", parsedURL.Path)
	}
	signedHeaders := strings.Split(parsedURL.Query().Get("X-Amz-SignedHeaders"), ";")
	hasCT, hasCL := false, false
	for _, h := range signedHeaders {
		if h == "content-type" {
			hasCT = true
		}
		if h == "content-length" {
			hasCL = true
		}
	}
	if !hasCT || !hasCL {
		t.Fatalf("expected content-type and content-length in X-Amz-SignedHeaders, got %v", signedHeaders)
	}
	if up.Headers["Content-Type"] != "image/heic" {
		t.Fatalf("missing Content-Type header: %v", up.Headers)
	}
	if _, hasKMS := up.Headers["x-amz-server-side-encryption"]; hasKMS {
		t.Fatalf("local endpoint should not emit SSE-KMS headers: %v", up.Headers)
	}

	// AWS endpoint (Endpoint == ""): tenant CMK SSE-KMS headers emitted & signed.
	awsClient, err := NewS3Client(ctx, S3Config{
		Region:           "ap-southeast-2",
		AccessKeyID:      "test-access-key",
		SecretAccessKey:  "test-secret-key",
		QuarantineBucket: "blakpath-quarantine",
		EvidenceBucket:   "blakpath-evidence",
	}, TenantKeyCheckerFunc(activeKeyChecker))
	if err != nil {
		t.Fatalf("NewS3Client aws: %v", err)
	}
	awsUp, err := awsClient.PresignUpload(ctx, PresignUploadParams{
		OrgID:         "org-1",
		Key:           "org-1/applications/app-1/evidence/ev-1",
		ContentType:   "application/pdf",
		ContentLength: 1024,
	})
	if err != nil {
		t.Fatalf("PresignUpload aws: %v", err)
	}
	if awsUp.Headers["x-amz-server-side-encryption"] != "aws:kms" ||
		awsUp.Headers["x-amz-server-side-encryption-aws-kms-key-id"] != testKeyARN ||
		awsUp.Headers["x-amz-server-side-encryption-bucket-key-enabled"] != "false" {
		t.Fatalf("missing expected KMS headers: %v", awsUp.Headers)
	}

	// Cross-tenant refused.
	if _, err := localClient.PresignUpload(ctx, PresignUploadParams{
		OrgID:         "org-1",
		Key:           "org-2/applications/app-1/evidence/ev-1",
		ContentType:   "application/pdf",
		ContentLength: 10,
	}); !errors.Is(err, ErrKeyNotOwned) {
		t.Fatalf("expected ErrKeyNotOwned, got %v", err)
	}

	// Fail-closed when tenant key is disabled/unavailable.
	keyErr := errors.New("tenant key disabled")
	disabledClient, _ := NewS3Client(ctx, S3Config{
		Region:           "ap-southeast-2",
		Endpoint:         "http://minio.test:9000",
		AccessKeyID:      "k",
		SecretAccessKey:  "s",
		QuarantineBucket: "q",
		EvidenceBucket:   "e",
	}, TenantKeyCheckerFunc(func(context.Context, string) (string, error) {
		return "", keyErr
	}))
	if _, err := disabledClient.PresignUpload(ctx, PresignUploadParams{
		OrgID:         "org-1",
		Key:           "org-1/ev-1",
		ContentType:   "application/pdf",
		ContentLength: 10,
	}); !errors.Is(err, keyErr) {
		t.Fatalf("expected keyErr fail-closed, got %v", err)
	}
}

func TestPresignDownload(t *testing.T) {
	ctx := context.Background()
	client, err := NewS3Client(ctx, S3Config{
		Region:           "ap-southeast-2",
		Endpoint:         "http://minio.test:9000",
		AccessKeyID:      "test-access-key",
		SecretAccessKey:  "test-secret-key",
		QuarantineBucket: "blakpath-quarantine",
		EvidenceBucket:   "blakpath-evidence",
	}, TenantKeyCheckerFunc(activeKeyChecker))
	if err != nil {
		t.Fatalf("NewS3Client: %v", err)
	}

	dl, err := client.PresignDownload(ctx, PresignDownloadParams{
		OrgID:    "org-1",
		Key:      "org-1/applications/app-1/ev.pdf",
		FileName: `bad "name"\r\n;inject.pdf`,
	})
	if err != nil {
		t.Fatalf("PresignDownload attachment: %v", err)
	}
	if dl.ExpiresIn != 300 {
		t.Fatalf("expected 300s TTL, got %d", dl.ExpiresIn)
	}
	u, _ := url.Parse(dl.URL)
	q := u.Query()
	if q.Get("response-cache-control") != "no-store" {
		t.Fatalf("expected response-cache-control=no-store, got %q", q.Get("response-cache-control"))
	}
	disp := q.Get("response-content-disposition")
	if !strings.HasPrefix(disp, `attachment; filename="`) || strings.Contains(disp, "\r") || strings.Contains(disp, "\n") {
		t.Fatalf("unsafe disposition: %q", disp)
	}
	if q.Get("response-content-type") != "" {
		t.Fatalf("attachment should not override content-type, got %q", q.Get("response-content-type"))
	}

	// Inline certificate preview sets inline disposition + application/pdf.
	inlineDL, err := client.PresignDownload(ctx, PresignDownloadParams{
		OrgID:       "org-1",
		Key:         "org-1/certificates/cert-1.pdf",
		FileName:    "draft.pdf",
		Disposition: "inline",
	})
	if err != nil {
		t.Fatalf("PresignDownload inline: %v", err)
	}
	u2, _ := url.Parse(inlineDL.URL)
	if u2.Query().Get("response-content-disposition") != `inline; filename="draft.pdf"` {
		t.Fatalf("unexpected inline disposition: %q", u2.Query().Get("response-content-disposition"))
	}
	if u2.Query().Get("response-content-type") != "application/pdf" {
		t.Fatalf("expected application/pdf for inline, got %q", u2.Query().Get("response-content-type"))
	}
}

type mockS3API struct {
	mu           sync.Mutex
	putInputs    []*s3.PutObjectInput
	copyInputs   []*s3.CopyObjectInput
	deleteInputs []*s3.DeleteObjectInput
	deletedVers  []string
	listPages    []*s3.ListObjectVersionsOutput
	listIdx      int
	deleteErrors []types.Error
	getBody      []byte
	headOut      *s3.HeadObjectOutput
	headBucketEr error
}

func (m *mockS3API) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.putInputs = append(m.putInputs, in)
	return &s3.PutObjectOutput{}, nil
}

func (m *mockS3API) GetObject(_ context.Context, _ *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(m.getBody))}, nil
}

func (m *mockS3API) HeadObject(_ context.Context, _ *s3.HeadObjectInput, _ ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	return m.headOut, nil
}

func (m *mockS3API) CopyObject(_ context.Context, in *s3.CopyObjectInput, _ ...func(*s3.Options)) (*s3.CopyObjectOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.copyInputs = append(m.copyInputs, in)
	return &s3.CopyObjectOutput{}, nil
}

func (m *mockS3API) DeleteObject(_ context.Context, in *s3.DeleteObjectInput, _ ...func(*s3.Options)) (*s3.DeleteObjectOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deleteInputs = append(m.deleteInputs, in)
	return &s3.DeleteObjectOutput{}, nil
}

func (m *mockS3API) DeleteObjects(_ context.Context, in *s3.DeleteObjectsInput, _ ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, o := range in.Delete.Objects {
		m.deletedVers = append(m.deletedVers, aws.ToString(o.VersionId))
	}
	return &s3.DeleteObjectsOutput{Errors: m.deleteErrors}, nil
}

func (m *mockS3API) ListObjectVersions(_ context.Context, _ *s3.ListObjectVersionsInput, _ ...func(*s3.Options)) (*s3.ListObjectVersionsOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.listPages) == 0 {
		return &s3.ListObjectVersionsOutput{}, nil
	}
	idx := m.listIdx
	if idx >= len(m.listPages) {
		idx = len(m.listPages) - 1
	}
	m.listIdx++
	return m.listPages[idx], nil
}

func (m *mockS3API) HeadBucket(_ context.Context, _ *s3.HeadBucketInput, _ ...func(*s3.Options)) (*s3.HeadBucketOutput, error) {
	return &s3.HeadBucketOutput{}, m.headBucketEr
}

func TestS3OperationsAndVersionDelete(t *testing.T) {
	ctx := context.Background()
	mock := &mockS3API{
		getBody: []byte("hello evidence"),
		headOut: &s3.HeadObjectOutput{
			ContentLength:        aws.Int64(14),
			ContentType:          aws.String("application/pdf"),
			ETag:                 aws.String(`"etag-1"`),
			ServerSideEncryption: types.ServerSideEncryptionAwsKms,
			SSEKMSKeyId:          aws.String(testKeyARN),
			BucketKeyEnabled:     aws.Bool(false),
		},
	}
	client := &S3Client{
		api: mock,
		cfg: S3Config{
			QuarantineBucket: "quarantine",
			EvidenceBucket:   "evidence",
		},
		keys: TenantKeyCheckerFunc(activeKeyChecker),
	}

	// PutObjectBytes with tenant CMK
	if err := client.PutObjectBytes(ctx, PutObjectParams{
		Bucket:      "evidence",
		Key:         "org-1/certs/c1.pdf",
		Body:        []byte("%PDF-1.4"),
		ContentType: "application/pdf",
		OrgID:       "org-1",
		Lifecycle:   "export",
	}); err != nil {
		t.Fatalf("PutObjectBytes: %v", err)
	}
	if len(mock.putInputs) != 1 || mock.putInputs[0].ServerSideEncryption != types.ServerSideEncryptionAwsKms ||
		aws.ToString(mock.putInputs[0].SSEKMSKeyId) != testKeyARN || aws.ToBool(mock.putInputs[0].BucketKeyEnabled) {
		t.Fatalf("unexpected put SSE settings: %+v", mock.putInputs[0])
	}
	if aws.ToString(mock.putInputs[0].Tagging) != "blakpath-lifecycle=export" {
		t.Fatalf("unexpected tagging: %q", aws.ToString(mock.putInputs[0].Tagging))
	}

	// GetObjectBytes
	got, err := client.GetObjectBytes(ctx, GetObjectParams{Bucket: "evidence", Key: "org-1/ev", OrgID: "org-1"})
	if err != nil || string(got) != "hello evidence" {
		t.Fatalf("GetObjectBytes got %q err %v", string(got), err)
	}

	// HeadObject + TenantKeyARNFromHead
	head, err := client.HeadObject(ctx, HeadObjectParams{Bucket: "evidence", Key: "org-1/ev", OrgID: "org-1"})
	if err != nil || head.ETag != `"etag-1"` || TenantKeyARNFromHead(head) != testKeyARN {
		t.Fatalf("HeadObject unexpected: %+v err=%v", head, err)
	}

	// MoveQuarantineToEvidence
	bkt, key, err := client.MoveQuarantineToEvidence(ctx, MoveToEvidenceParams{
		OrgID:       "org-1",
		Key:         "org-1/ev-1",
		ContentType: "image/png",
		IfMatch:     `"etag-1"`,
	})
	if err != nil || bkt != "evidence" || key != "org-1/ev-1" {
		t.Fatalf("MoveQuarantineToEvidence: bkt=%q key=%q err=%v", bkt, key, err)
	}
	if len(mock.copyInputs) != 1 || aws.ToString(mock.copyInputs[0].CopySourceIfMatch) != `"etag-1"` ||
		aws.ToString(mock.copyInputs[0].CopySource) != "/quarantine/org-1/ev-1" {
		t.Fatalf("unexpected copy input: %+v", mock.copyInputs[0])
	}
	if len(mock.deleteInputs) != 1 || aws.ToString(mock.deleteInputs[0].Bucket) != "quarantine" {
		t.Fatalf("expected quarantine delete, got %+v", mock.deleteInputs)
	}

	// CheckHealth
	if err := client.CheckHealth(ctx); err != nil {
		t.Fatalf("CheckHealth: %v", err)
	}

	// DeleteAllObjectVersions: deletes exact key versions & delete markers, ignores sibling prefix.
	targetKey := "org-1/evidence-file"
	mock.listPages = []*s3.ListObjectVersionsOutput{
		{
			Versions: []types.ObjectVersion{
				{Key: aws.String(targetKey), VersionId: aws.String("v1")},
				{Key: aws.String(targetKey), VersionId: aws.String("v2")},
				{Key: aws.String(targetKey + "-other"), VersionId: aws.String("leave")},
			},
			DeleteMarkers: []types.DeleteMarkerEntry{
				{Key: aws.String(targetKey), VersionId: aws.String("m1")},
			},
		},
		{},
	}
	if err := client.DeleteAllObjectVersions(ctx, "evidence", targetKey); err != nil {
		t.Fatalf("DeleteAllObjectVersions: %v", err)
	}
	if strings.Join(mock.deletedVers, ",") != "v1,v2,m1" {
		t.Fatalf("expected v1,v2,m1 deleted, got %v", mock.deletedVers)
	}

	// DeleteAllObjectVersions error propagation
	mockErr := &mockS3API{
		listPages: []*s3.ListObjectVersionsOutput{
			{Versions: []types.ObjectVersion{{Key: aws.String(targetKey), VersionId: aws.String("v1")}}},
		},
		deleteErrors: []types.Error{{Message: aws.String("AccessDenied")}},
	}
	clientErr := &S3Client{api: mockErr}
	if err := clientErr.DeleteAllObjectVersions(ctx, "evidence", targetKey); err == nil || !strings.Contains(err.Error(), "AccessDenied") {
		t.Fatalf("expected AccessDenied error, got %v", err)
	}
}

// ---------------------------------------------------------------------------
// ClamAV tests
// ---------------------------------------------------------------------------

func TestParseClamdResponse(t *testing.T) {
	v, err := ParseClamdResponse("stream: OK\x00")
	if err != nil || !v.Clean || v.Signature != "" {
		t.Fatalf("OK failed: %+v %v", v, err)
	}
	v, err = ParseClamdResponse("stream: Eicar-Test-Signature FOUND\x00")
	if err != nil || v.Clean || v.Signature != "Eicar-Test-Signature" {
		t.Fatalf("FOUND failed: %+v %v", v, err)
	}
	for _, raw := range []string{"", "\x00", "INSTREAM size limit exceeded. ERROR\x00", "WEIRD REPLY\x00"} {
		if _, err := ParseClamdResponse(raw); !errors.Is(err, ErrClamAVProtocol) {
			t.Fatalf("expected ErrClamAVProtocol for %q, got %v", raw, err)
		}
	}
}

func startMockClamd(t *testing.T, handler func(net.Conn)) (string, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				handler(conn)
			}(c)
		}
	}()
	tcpAddr := ln.Addr().(*net.TCPAddr)
	return "127.0.0.1", tcpAddr.Port
}

func readClamdCommand(conn net.Conn) (string, error) {
	var b []byte
	one := make([]byte, 1)
	for {
		if _, err := io.ReadFull(conn, one); err != nil {
			return "", err
		}
		if one[0] == 0 {
			return string(b), nil
		}
		b = append(b, one[0])
	}
}

func readInstreamPayload(conn net.Conn) ([]byte, error) {
	var out bytes.Buffer
	var lenBuf [4]byte
	for {
		if _, err := io.ReadFull(conn, lenBuf[:]); err != nil {
			return nil, err
		}
		n := binary.BigEndian.Uint32(lenBuf[:])
		if n == 0 {
			return out.Bytes(), nil
		}
		chunk := make([]byte, n)
		if _, err := io.ReadFull(conn, chunk); err != nil {
			return nil, err
		}
		out.Write(chunk)
	}
}

func TestClamAVStreamPingVersion(t *testing.T) {
	ctx := context.Background()
	payload := bytes.Repeat([]byte("blakpath-clean-data-"), 5000) // ~100 KiB -> multiple 64 KiB chunks

	var receivedMu sync.Mutex
	var received []byte

	host, port := startMockClamd(t, func(conn net.Conn) {
		cmd, err := readClamdCommand(conn)
		if err != nil {
			return
		}
		switch cmd {
		case "zPING":
			_, _ = conn.Write([]byte("PONG\x00"))
		case "zVERSION":
			_, _ = conn.Write([]byte("ClamAV 1.4.0/27000/Mon Jan 01 00:00:00 2027\x00"))
		case "zINSTREAM":
			data, err := readInstreamPayload(conn)
			if err != nil {
				return
			}
			receivedMu.Lock()
			received = data
			receivedMu.Unlock()
			if bytes.Contains(data, []byte("EICAR")) {
				_, _ = conn.Write([]byte("stream: Win.Test.EICAR_HDB-1 FOUND\x00"))
			} else {
				_, _ = conn.Write([]byte("stream: OK\x00"))
			}
		}
	})

	if err := Ping(ctx, host, port); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	ver, err := Version(ctx, host, port)
	if err != nil || !strings.HasPrefix(ver, "ClamAV 1.4.0") {
		t.Fatalf("Version: got %q err %v", ver, err)
	}

	// Clean multi-chunk scan
	verdict, err := ScanStream(ctx, host, port, bytes.NewReader(payload), 5*time.Second)
	if err != nil || !verdict.Clean {
		t.Fatalf("clean scan failed: %+v %v", verdict, err)
	}
	receivedMu.Lock()
	if !bytes.Equal(received, payload) {
		t.Fatalf("framed payload mismatch: got %d bytes, want %d bytes", len(received), len(payload))
	}
	receivedMu.Unlock()

	// Infected scan
	infected, err := ScanStream(ctx, host, port, strings.NewReader("X5O!EICAR-STANDARD"), 5*time.Second)
	if err != nil || infected.Clean || infected.Signature != "Win.Test.EICAR_HDB-1" {
		t.Fatalf("infected scan failed: %+v %v", infected, err)
	}

	// Fail-secure on timeout
	hangHost, hangPort := startMockClamd(t, func(conn net.Conn) {
		time.Sleep(500 * time.Millisecond)
	})
	if _, err := ScanStream(ctx, hangHost, hangPort, strings.NewReader("hi"), 60*time.Millisecond); !errors.Is(err, ErrClamAVUnavailable) {
		t.Fatalf("expected ErrClamAVUnavailable on timeout, got %v", err)
	}

	// Fail-secure on early clamd ERROR
	errHost, errPort := startMockClamd(t, func(conn net.Conn) {
		_, _ = readClamdCommand(conn)
		_, _ = conn.Write([]byte("INSTREAM size limit exceeded. ERROR\x00"))
	})
	if _, err := ScanStream(ctx, errHost, errPort, bytes.NewReader(payload), 2*time.Second); !errors.Is(err, ErrClamAVProtocol) {
		t.Fatalf("expected ErrClamAVProtocol on clamd ERROR, got %v", err)
	}
}
