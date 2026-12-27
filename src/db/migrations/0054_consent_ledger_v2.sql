ALTER TABLE "consent_records" ALTER COLUMN "subject_user_id" DROP NOT NULL;--> statement-breakpoint
ALTER TABLE "consent_records" ADD COLUMN "client_id" uuid;--> statement-breakpoint
ALTER TABLE "consent_records" ADD COLUMN "method" text DEFAULT 'staff_recorded' NOT NULL;--> statement-breakpoint
ALTER TABLE "consent_records" ADD COLUMN "witness_name" text;--> statement-breakpoint
ALTER TABLE "consent_records" ADD COLUMN "guardian_name" text;--> statement-breakpoint
ALTER TABLE "consent_records" ADD COLUMN "guardian_relationship" text;--> statement-breakpoint
ALTER TABLE "consent_records" ADD COLUMN "wording_version" text;--> statement-breakpoint
ALTER TABLE "consent_records" ADD COLUMN "wording_sha256" text;--> statement-breakpoint
ALTER TABLE "consent_records" ADD CONSTRAINT "consent_records_client_id_clients_id_fk" FOREIGN KEY ("client_id") REFERENCES "public"."clients"("id") ON DELETE cascade ON UPDATE no action NOT VALID;--> statement-breakpoint
ALTER TABLE "consent_records" VALIDATE CONSTRAINT "consent_records_client_id_clients_id_fk";--> statement-breakpoint
ALTER TABLE "consent_records" ADD CONSTRAINT "consent_subject_or_client_chk" CHECK ("consent_records"."subject_user_id" is not null or "consent_records"."client_id" is not null) NOT VALID;--> statement-breakpoint
ALTER TABLE "consent_records" VALIDATE CONSTRAINT "consent_subject_or_client_chk";--> statement-breakpoint
CREATE INDEX CONCURRENTLY IF NOT EXISTS "representative_authorisations_org_consent_idx" ON "representative_authorisations" USING btree ("organisation_id","consent_record_id");--> statement-breakpoint
CREATE INDEX CONCURRENTLY IF NOT EXISTS "consent_org_client_idx" ON "consent_records" USING btree ("organisation_id","client_id");
