-- Votes, conflict declarations and consent records are governance records.
-- Deleting an account must be refused while they exist, not erase them.
ALTER TABLE "conflict_declarations" DROP CONSTRAINT "conflict_declarations_declared_by_user_id_users_id_fk";--> statement-breakpoint
ALTER TABLE "conflict_declarations" ADD CONSTRAINT "conflict_declarations_declared_by_user_id_users_id_fk" FOREIGN KEY ("declared_by_user_id") REFERENCES "public"."users"("id") ON DELETE restrict ON UPDATE no action NOT VALID;--> statement-breakpoint
ALTER TABLE "decision_votes" DROP CONSTRAINT "decision_votes_voter_user_id_users_id_fk";--> statement-breakpoint
ALTER TABLE "decision_votes" ADD CONSTRAINT "decision_votes_voter_user_id_users_id_fk" FOREIGN KEY ("voter_user_id") REFERENCES "public"."users"("id") ON DELETE restrict ON UPDATE no action NOT VALID;--> statement-breakpoint
ALTER TABLE "consent_records" DROP CONSTRAINT "consent_records_subject_user_id_users_id_fk";--> statement-breakpoint
ALTER TABLE "consent_records" ADD CONSTRAINT "consent_records_subject_user_id_users_id_fk" FOREIGN KEY ("subject_user_id") REFERENCES "public"."users"("id") ON DELETE restrict ON UPDATE no action NOT VALID;--> statement-breakpoint
ALTER TABLE "conflict_declarations" VALIDATE CONSTRAINT "conflict_declarations_declared_by_user_id_users_id_fk";--> statement-breakpoint
ALTER TABLE "decision_votes" VALIDATE CONSTRAINT "decision_votes_voter_user_id_users_id_fk";--> statement-breakpoint
ALTER TABLE "consent_records" VALIDATE CONSTRAINT "consent_records_subject_user_id_users_id_fk";
