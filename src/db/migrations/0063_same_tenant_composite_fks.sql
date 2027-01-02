CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS "applications_org_id_id_unique" ON "applications" USING btree ("organisation_id","id");--> statement-breakpoint
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS "meetings_org_id_id_unique" ON "meetings" USING btree ("organisation_id","id");--> statement-breakpoint
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS "decisions_org_id_id_unique" ON "decisions" USING btree ("organisation_id","id");--> statement-breakpoint
ALTER TABLE "applications" ADD CONSTRAINT "applications_org_id_id_unique" UNIQUE USING INDEX "applications_org_id_id_unique";--> statement-breakpoint
ALTER TABLE "meetings" ADD CONSTRAINT "meetings_org_id_id_unique" UNIQUE USING INDEX "meetings_org_id_id_unique";--> statement-breakpoint
ALTER TABLE "decisions" ADD CONSTRAINT "decisions_org_id_id_unique" UNIQUE USING INDEX "decisions_org_id_id_unique";--> statement-breakpoint
ALTER TABLE "application_assignments" ADD CONSTRAINT "application_assignments_org_application_same_org_fk" FOREIGN KEY ("organisation_id","application_id") REFERENCES "public"."applications"("organisation_id","id") ON DELETE cascade ON UPDATE no action NOT VALID;--> statement-breakpoint
ALTER TABLE "application_notes" ADD CONSTRAINT "application_notes_org_application_same_org_fk" FOREIGN KEY ("organisation_id","application_id") REFERENCES "public"."applications"("organisation_id","id") ON DELETE cascade ON UPDATE no action NOT VALID;--> statement-breakpoint
ALTER TABLE "application_status_history" ADD CONSTRAINT "application_status_history_org_application_same_org_fk" FOREIGN KEY ("organisation_id","application_id") REFERENCES "public"."applications"("organisation_id","id") ON DELETE cascade ON UPDATE no action NOT VALID;--> statement-breakpoint
ALTER TABLE "evidence" ADD CONSTRAINT "evidence_org_application_same_org_fk" FOREIGN KEY ("organisation_id","application_id") REFERENCES "public"."applications"("organisation_id","id") ON DELETE cascade ON UPDATE no action NOT VALID;--> statement-breakpoint
ALTER TABLE "evidence_requests" ADD CONSTRAINT "evidence_requests_org_application_same_org_fk" FOREIGN KEY ("organisation_id","application_id") REFERENCES "public"."applications"("organisation_id","id") ON DELETE cascade ON UPDATE no action NOT VALID;--> statement-breakpoint
ALTER TABLE "reviews" ADD CONSTRAINT "reviews_org_application_same_org_fk" FOREIGN KEY ("organisation_id","application_id") REFERENCES "public"."applications"("organisation_id","id") ON DELETE cascade ON UPDATE no action NOT VALID;--> statement-breakpoint
ALTER TABLE "conflict_declarations" ADD CONSTRAINT "conflict_declarations_org_application_same_org_fk" FOREIGN KEY ("organisation_id","application_id") REFERENCES "public"."applications"("organisation_id","id") ON DELETE cascade ON UPDATE no action NOT VALID;--> statement-breakpoint
ALTER TABLE "conflict_declarations" ADD CONSTRAINT "conflict_declarations_org_meeting_same_org_fk" FOREIGN KEY ("organisation_id","meeting_id") REFERENCES "public"."meetings"("organisation_id","id") ON DELETE set null ("meeting_id") ON UPDATE no action NOT VALID;--> statement-breakpoint
ALTER TABLE "meeting_agenda_items" ADD CONSTRAINT "meeting_agenda_items_org_meeting_same_org_fk" FOREIGN KEY ("organisation_id","meeting_id") REFERENCES "public"."meetings"("organisation_id","id") ON DELETE cascade ON UPDATE no action NOT VALID;--> statement-breakpoint
ALTER TABLE "meeting_agenda_items" ADD CONSTRAINT "meeting_agenda_items_org_application_same_org_fk" FOREIGN KEY ("organisation_id","application_id") REFERENCES "public"."applications"("organisation_id","id") ON DELETE cascade ON UPDATE no action NOT VALID;--> statement-breakpoint
ALTER TABLE "meeting_attendance" ADD CONSTRAINT "meeting_attendance_org_meeting_same_org_fk" FOREIGN KEY ("organisation_id","meeting_id") REFERENCES "public"."meetings"("organisation_id","id") ON DELETE cascade ON UPDATE no action NOT VALID;--> statement-breakpoint
ALTER TABLE "decision_votes" ADD CONSTRAINT "decision_votes_org_decision_same_org_fk" FOREIGN KEY ("organisation_id","decision_id") REFERENCES "public"."decisions"("organisation_id","id") ON DELETE cascade ON UPDATE no action NOT VALID;--> statement-breakpoint
ALTER TABLE "decisions" ADD CONSTRAINT "decisions_org_application_same_org_fk" FOREIGN KEY ("organisation_id","application_id") REFERENCES "public"."applications"("organisation_id","id") ON DELETE cascade ON UPDATE no action NOT VALID;--> statement-breakpoint
ALTER TABLE "decisions" ADD CONSTRAINT "decisions_org_meeting_same_org_fk" FOREIGN KEY ("organisation_id","meeting_id") REFERENCES "public"."meetings"("organisation_id","id") ON DELETE set null ("meeting_id") ON UPDATE no action NOT VALID;--> statement-breakpoint
ALTER TABLE "certificates" ADD CONSTRAINT "certificates_org_application_same_org_fk" FOREIGN KEY ("organisation_id","application_id") REFERENCES "public"."applications"("organisation_id","id") ON DELETE cascade ON UPDATE no action NOT VALID;--> statement-breakpoint
ALTER TABLE "certificates" ADD CONSTRAINT "certificates_org_decision_same_org_fk" FOREIGN KEY ("organisation_id","decision_id") REFERENCES "public"."decisions"("organisation_id","id") ON DELETE cascade ON UPDATE no action NOT VALID;--> statement-breakpoint
ALTER TABLE "application_assignments" VALIDATE CONSTRAINT "application_assignments_org_application_same_org_fk";--> statement-breakpoint
ALTER TABLE "application_notes" VALIDATE CONSTRAINT "application_notes_org_application_same_org_fk";--> statement-breakpoint
ALTER TABLE "application_status_history" VALIDATE CONSTRAINT "application_status_history_org_application_same_org_fk";--> statement-breakpoint
ALTER TABLE "evidence" VALIDATE CONSTRAINT "evidence_org_application_same_org_fk";--> statement-breakpoint
ALTER TABLE "evidence_requests" VALIDATE CONSTRAINT "evidence_requests_org_application_same_org_fk";--> statement-breakpoint
ALTER TABLE "reviews" VALIDATE CONSTRAINT "reviews_org_application_same_org_fk";--> statement-breakpoint
ALTER TABLE "conflict_declarations" VALIDATE CONSTRAINT "conflict_declarations_org_application_same_org_fk";--> statement-breakpoint
ALTER TABLE "conflict_declarations" VALIDATE CONSTRAINT "conflict_declarations_org_meeting_same_org_fk";--> statement-breakpoint
ALTER TABLE "meeting_agenda_items" VALIDATE CONSTRAINT "meeting_agenda_items_org_meeting_same_org_fk";--> statement-breakpoint
ALTER TABLE "meeting_agenda_items" VALIDATE CONSTRAINT "meeting_agenda_items_org_application_same_org_fk";--> statement-breakpoint
ALTER TABLE "meeting_attendance" VALIDATE CONSTRAINT "meeting_attendance_org_meeting_same_org_fk";--> statement-breakpoint
ALTER TABLE "decision_votes" VALIDATE CONSTRAINT "decision_votes_org_decision_same_org_fk";--> statement-breakpoint
ALTER TABLE "decisions" VALIDATE CONSTRAINT "decisions_org_application_same_org_fk";--> statement-breakpoint
ALTER TABLE "decisions" VALIDATE CONSTRAINT "decisions_org_meeting_same_org_fk";--> statement-breakpoint
ALTER TABLE "certificates" VALIDATE CONSTRAINT "certificates_org_application_same_org_fk";--> statement-breakpoint
ALTER TABLE "certificates" VALIDATE CONSTRAINT "certificates_org_decision_same_org_fk";
