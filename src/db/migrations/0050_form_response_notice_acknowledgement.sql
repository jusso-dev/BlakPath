ALTER TABLE "form_responses" ADD COLUMN "notice_acknowledged_at" timestamp with time zone;--> statement-breakpoint
ALTER TABLE "form_responses" ADD COLUMN "notice_version" text;--> statement-breakpoint
ALTER TABLE "form_responses" ADD COLUMN "notice_sha256" text;