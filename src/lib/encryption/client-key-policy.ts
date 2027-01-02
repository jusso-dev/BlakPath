/**
 * Key policy a client (or the BlakPath-managed tenant stack) attaches to one
 * symmetric CMK. The workload role may wrap and unwrap only when the encryption
 * context names this organisation, and only when the calling IAM principal
 * belongs to the BlakPath account (`aws:PrincipalAccount`).
 *
 * Direct IAM calls to KMS populate `aws:PrincipalAccount` (not
 * `aws:SourceAccount`, which is only populated for AWS service principals).
 * `kms:DescribeKey` is a separate statement because DescribeKey carries no
 * encryption context.
 *
 * S3 SSE-KMS (`BucketKeyEnabled: false`) calls KMS on behalf of the workload
 * role via `kms:ViaService` without `kms:EncryptionContext:org_id`; a separate
 * `BlakPathObjectSse` statement scopes those calls to this organisation's S3
 * object prefix (`kms:EncryptionContext:aws:s3:arn`) so direct KMS calls still
 * require `kms:EncryptionContext:org_id`.
 */

export const CLIENT_KEY_CRYPTO_ACTIONS = [
  'kms:Decrypt',
  'kms:Encrypt',
  'kms:GenerateDataKey',
] as const;

export const CLIENT_KEY_DESCRIBE_ACTION = 'kms:DescribeKey';

export const DEFAULT_S3_BUCKET_ARNS = [
  'arn:aws:s3:::blakpath-evidence',
  'arn:aws:s3:::blakpath-quarantine',
] as const;

const S3_BUCKET_ARN_PATTERN = /^arn:aws:s3:::[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$/;

export interface ClientKeyPolicyInput {
  readonly organisationId: string;
  readonly workloadRoleArns: readonly string[];
  readonly blakPathAccountId: string;
  /** Account root that retains key administration. Not the workload role. */
  readonly adminRootArn: string;
  /** Deployment AWS region used for `kms:ViaService` (defaults to `ap-southeast-2`). */
  readonly region?: string;
  /**
   * S3 bucket ARNs whose `<organisationId>/*` prefix may use this key via
   * S3 SSE-KMS. Defaults to `DEFAULT_S3_BUCKET_ARNS` (never a wildcard bucket,
   * because IAM `StringLike` `*` crosses `/` path boundaries).
   */
  readonly s3BucketArns?: readonly string[];
}

interface PolicyStatement {
  readonly Sid: string;
  readonly Effect: 'Allow';
  readonly Principal: { readonly AWS: string | readonly string[] };
  readonly Action: string | readonly string[];
  readonly Resource: '*';
  readonly Condition?: {
    readonly StringEquals?: Readonly<Record<string, string>>;
    readonly StringLike?: Readonly<Record<string, string | readonly string[]>>;
  };
}

export interface ClientKeyPolicyDocument {
  readonly Version: '2012-10-17';
  readonly Statement: readonly PolicyStatement[];
}

export function buildClientKeyPolicy(
  input: ClientKeyPolicyInput,
): ClientKeyPolicyDocument {
  const roles =
    input.workloadRoleArns.length === 1
      ? input.workloadRoleArns[0]!
      : input.workloadRoleArns;
  const region = input.region ?? 'ap-southeast-2';
  const bucketArns =
    input.s3BucketArns && input.s3BucketArns.length > 0
      ? input.s3BucketArns
      : DEFAULT_S3_BUCKET_ARNS;
  for (const arn of bucketArns) {
    if (!S3_BUCKET_ARN_PATTERN.test(arn)) {
      throw new Error(`Invalid S3 bucket ARN for client key policy: ${arn}`);
    }
  }
  const s3Prefixes = bucketArns.map((arn) => `${arn}/${input.organisationId}/*`);
  const s3ArnCondition = s3Prefixes.length === 1 ? s3Prefixes[0]! : s3Prefixes;

  return {
    Version: '2012-10-17',
    Statement: [
      {
        Sid: 'AccountAdmin',
        Effect: 'Allow',
        Principal: { AWS: input.adminRootArn },
        Action: 'kms:*',
        Resource: '*',
      },
      {
        Sid: 'BlakPathEnvelope',
        Effect: 'Allow',
        Principal: { AWS: roles },
        Action: CLIENT_KEY_CRYPTO_ACTIONS,
        Resource: '*',
        Condition: {
          StringEquals: {
            'kms:EncryptionContext:org_id': input.organisationId,
            'aws:PrincipalAccount': input.blakPathAccountId,
          },
        },
      },
      {
        Sid: 'BlakPathDescribe',
        Effect: 'Allow',
        Principal: { AWS: roles },
        Action: CLIENT_KEY_DESCRIBE_ACTION,
        Resource: '*',
        Condition: {
          StringEquals: {
            'aws:PrincipalAccount': input.blakPathAccountId,
          },
        },
      },
      {
        Sid: 'BlakPathObjectSse',
        Effect: 'Allow',
        Principal: { AWS: roles },
        Action: CLIENT_KEY_CRYPTO_ACTIONS,
        Resource: '*',
        Condition: {
          StringEquals: {
            'aws:PrincipalAccount': input.blakPathAccountId,
            'kms:ViaService': `s3.${region}.amazonaws.com`,
          },
          StringLike: {
            'kms:EncryptionContext:aws:s3:arn': s3ArnCondition,
          },
        },
      },
    ],
  };
}
