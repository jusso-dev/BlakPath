CREATE TABLE "rights_requests" (
	"id" uuid PRIMARY KEY NOT NULL,
	"organisation_id" uuid NOT NULL,
	"request_type" text NOT NULL,
	"status" text DEFAULT 'received' NOT NULL,
	"application_id" uuid,
	"client_id" uuid,
	"requester_name" text,
	"requester_contact" text,
	"notes" text,
	"received_on" date NOT NULL,
	"due_on" date NOT NULL,
	"original_due_on" date NOT NULL,
	"extension_reason" text,
	"extension_note" text,
	"refusal_reason" text,
	"outcome_note" text,
	"closed_at" timestamp with time zone,
	"recorded_by_user_id" uuid,
	"closed_by_user_id" uuid,
	"version" timestamp with time zone DEFAULT now() NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	"updated_at" timestamp with time zone DEFAULT now() NOT NULL,
	CONSTRAINT "rights_requests_subject_chk" CHECK ("rights_requests"."application_id" is not null or "rights_requests"."client_id" is not null or "rights_requests"."requester_name" is not null),
	CONSTRAINT "rights_requests_refusal_reason_chk" CHECK ("rights_requests"."status" <> 'refused' or "rights_requests"."refusal_reason" is not null),
	CONSTRAINT "rights_requests_due_on_chk" CHECK ("rights_requests"."due_on" >= "rights_requests"."received_on")
);
--> statement-breakpoint
ALTER TABLE "rights_requests" ADD CONSTRAINT "rights_requests_organisation_id_organisations_id_fk" FOREIGN KEY ("organisation_id") REFERENCES "public"."organisations"("id") ON DELETE cascade ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "rights_requests" ADD CONSTRAINT "rights_requests_application_id_applications_id_fk" FOREIGN KEY ("application_id") REFERENCES "public"."applications"("id") ON DELETE cascade ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "rights_requests" ADD CONSTRAINT "rights_requests_client_id_clients_id_fk" FOREIGN KEY ("client_id") REFERENCES "public"."clients"("id") ON DELETE cascade ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "rights_requests" ADD CONSTRAINT "rights_requests_recorded_by_user_id_users_id_fk" FOREIGN KEY ("recorded_by_user_id") REFERENCES "public"."users"("id") ON DELETE set null ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "rights_requests" ADD CONSTRAINT "rights_requests_closed_by_user_id_users_id_fk" FOREIGN KEY ("closed_by_user_id") REFERENCES "public"."users"("id") ON DELETE set null ON UPDATE no action;--> statement-breakpoint
CREATE INDEX "rights_requests_org_status_due_idx" ON "rights_requests" USING btree ("organisation_id","status","due_on");--> statement-breakpoint
CREATE INDEX "rights_requests_org_application_idx" ON "rights_requests" USING btree ("organisation_id","application_id");--> statement-breakpoint
CREATE INDEX "rights_requests_org_client_idx" ON "rights_requests" USING btree ("organisation_id","client_id");