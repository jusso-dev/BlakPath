ALTER TABLE "applications" ADD COLUMN "communications_paused_at" timestamp with time zone;--> statement-breakpoint
ALTER TABLE "applications" ADD COLUMN "communications_paused_by_user_id" uuid;--> statement-breakpoint
ALTER TABLE "applications" ADD COLUMN "communications_pause_reason" text;--> statement-breakpoint
ALTER TABLE "applications" ADD CONSTRAINT "applications_communications_paused_by_user_id_users_id_fk" FOREIGN KEY ("communications_paused_by_user_id") REFERENCES "public"."users"("id") ON DELETE set null ON UPDATE no action NOT VALID;--> statement-breakpoint
ALTER TABLE "applications" VALIDATE CONSTRAINT "applications_communications_paused_by_user_id_users_id_fk";
