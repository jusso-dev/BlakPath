CREATE TABLE "outlook_calendar_connections" (
	"id" uuid PRIMARY KEY NOT NULL,
	"organisation_id" uuid NOT NULL,
	"user_id" uuid NOT NULL,
	"microsoft_user_id" text NOT NULL,
	"microsoft_tenant_id" text,
	"microsoft_email" text,
	"microsoft_display_name" text,
	"access_token_enc" text NOT NULL,
	"refresh_token_enc" text NOT NULL,
	"token_expires_at" timestamp with time zone NOT NULL,
	"scopes" text NOT NULL,
	"outlook_calendar_id" text NOT NULL,
	"outlook_calendar_name" text NOT NULL,
	"sync_direction" text DEFAULT 'two_way' NOT NULL,
	"sync_events" boolean DEFAULT true NOT NULL,
	"sync_meetings" boolean DEFAULT true NOT NULL,
	"include_org_wide_events" boolean DEFAULT true NOT NULL,
	"import_private_as_busy" boolean DEFAULT true NOT NULL,
	"status" text DEFAULT 'active' NOT NULL,
	"delta_link_enc" text,
	"delta_window_start" timestamp with time zone,
	"delta_window_end" timestamp with time zone,
	"subscription_id" text,
	"subscription_client_state_hash" text,
	"subscription_expires_at" timestamp with time zone,
	"last_synced_at" timestamp with time zone,
	"last_inbound_at" timestamp with time zone,
	"last_outbound_at" timestamp with time zone,
	"last_error" text,
	"last_error_at" timestamp with time zone,
	"sync_lock_until" timestamp with time zone,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	"updated_at" timestamp with time zone DEFAULT now() NOT NULL
);
--> statement-breakpoint
CREATE TABLE "outlook_calendar_oauth_states" (
	"id" uuid PRIMARY KEY NOT NULL,
	"organisation_id" uuid NOT NULL,
	"user_id" uuid NOT NULL,
	"state_hash" text NOT NULL,
	"code_verifier_enc" text NOT NULL,
	"return_path" text DEFAULT '/meetings' NOT NULL,
	"expires_at" timestamp with time zone NOT NULL,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL
);
--> statement-breakpoint
CREATE TABLE "outlook_calendar_sync_items" (
	"id" uuid PRIMARY KEY NOT NULL,
	"organisation_id" uuid NOT NULL,
	"connection_id" uuid NOT NULL,
	"user_id" uuid NOT NULL,
	"entity_type" text NOT NULL,
	"calendar_event_id" uuid,
	"meeting_id" uuid,
	"outlook_calendar_id" text NOT NULL,
	"outlook_event_id" text NOT NULL,
	"outlook_ical_uid" text,
	"outlook_change_key" text,
	"origin" text NOT NULL,
	"last_synced_hash" text,
	"last_local_updated_at" timestamp with time zone,
	"last_remote_modified_at" timestamp with time zone,
	"last_synced_at" timestamp with time zone,
	"sync_state" text DEFAULT 'synced' NOT NULL,
	"last_error" text,
	"created_at" timestamp with time zone DEFAULT now() NOT NULL,
	"updated_at" timestamp with time zone DEFAULT now() NOT NULL
);
--> statement-breakpoint
CREATE TABLE "outlook_calendar_sync_runs" (
	"id" uuid PRIMARY KEY NOT NULL,
	"organisation_id" uuid NOT NULL,
	"connection_id" uuid NOT NULL,
	"trigger" text NOT NULL,
	"status" text DEFAULT 'running' NOT NULL,
	"pushed_created" integer DEFAULT 0 NOT NULL,
	"pushed_updated" integer DEFAULT 0 NOT NULL,
	"pushed_deleted" integer DEFAULT 0 NOT NULL,
	"pulled_created" integer DEFAULT 0 NOT NULL,
	"pulled_updated" integer DEFAULT 0 NOT NULL,
	"pulled_deleted" integer DEFAULT 0 NOT NULL,
	"skipped_count" integer DEFAULT 0 NOT NULL,
	"conflict_count" integer DEFAULT 0 NOT NULL,
	"error_message" text,
	"started_at" timestamp with time zone DEFAULT now() NOT NULL,
	"completed_at" timestamp with time zone
);
--> statement-breakpoint
ALTER TABLE "outlook_calendar_connections" ADD CONSTRAINT "outlook_calendar_connections_organisation_id_organisations_id_fk" FOREIGN KEY ("organisation_id") REFERENCES "public"."organisations"("id") ON DELETE cascade ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "outlook_calendar_connections" ADD CONSTRAINT "outlook_calendar_connections_user_id_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "outlook_calendar_oauth_states" ADD CONSTRAINT "outlook_calendar_oauth_states_organisation_id_organisations_id_fk" FOREIGN KEY ("organisation_id") REFERENCES "public"."organisations"("id") ON DELETE cascade ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "outlook_calendar_oauth_states" ADD CONSTRAINT "outlook_calendar_oauth_states_user_id_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "outlook_calendar_sync_items" ADD CONSTRAINT "outlook_calendar_sync_items_organisation_id_organisations_id_fk" FOREIGN KEY ("organisation_id") REFERENCES "public"."organisations"("id") ON DELETE cascade ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "outlook_calendar_sync_items" ADD CONSTRAINT "outlook_calendar_sync_items_connection_id_outlook_calendar_connections_id_fk" FOREIGN KEY ("connection_id") REFERENCES "public"."outlook_calendar_connections"("id") ON DELETE cascade ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "outlook_calendar_sync_items" ADD CONSTRAINT "outlook_calendar_sync_items_user_id_users_id_fk" FOREIGN KEY ("user_id") REFERENCES "public"."users"("id") ON DELETE cascade ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "outlook_calendar_sync_items" ADD CONSTRAINT "outlook_calendar_sync_items_calendar_event_id_calendar_events_id_fk" FOREIGN KEY ("calendar_event_id") REFERENCES "public"."calendar_events"("id") ON DELETE set null ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "outlook_calendar_sync_items" ADD CONSTRAINT "outlook_calendar_sync_items_meeting_id_meetings_id_fk" FOREIGN KEY ("meeting_id") REFERENCES "public"."meetings"("id") ON DELETE set null ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "outlook_calendar_sync_runs" ADD CONSTRAINT "outlook_calendar_sync_runs_organisation_id_organisations_id_fk" FOREIGN KEY ("organisation_id") REFERENCES "public"."organisations"("id") ON DELETE cascade ON UPDATE no action;--> statement-breakpoint
ALTER TABLE "outlook_calendar_sync_runs" ADD CONSTRAINT "outlook_calendar_sync_runs_connection_id_outlook_calendar_connections_id_fk" FOREIGN KEY ("connection_id") REFERENCES "public"."outlook_calendar_connections"("id") ON DELETE cascade ON UPDATE no action;--> statement-breakpoint
CREATE UNIQUE INDEX "outlook_connections_org_user_unique" ON "outlook_calendar_connections" USING btree ("organisation_id","user_id");--> statement-breakpoint
CREATE INDEX "outlook_connections_org_status_idx" ON "outlook_calendar_connections" USING btree ("organisation_id","status");--> statement-breakpoint
CREATE UNIQUE INDEX "outlook_connections_subscription_id_unique" ON "outlook_calendar_connections" USING btree ("subscription_id");--> statement-breakpoint
CREATE UNIQUE INDEX "outlook_oauth_states_state_hash_unique" ON "outlook_calendar_oauth_states" USING btree ("state_hash");--> statement-breakpoint
CREATE INDEX "outlook_oauth_states_org_user_idx" ON "outlook_calendar_oauth_states" USING btree ("organisation_id","user_id");--> statement-breakpoint
CREATE INDEX "outlook_oauth_states_expires_idx" ON "outlook_calendar_oauth_states" USING btree ("expires_at");--> statement-breakpoint
CREATE UNIQUE INDEX "outlook_sync_items_conn_outlook_event_unique" ON "outlook_calendar_sync_items" USING btree ("connection_id","outlook_event_id");--> statement-breakpoint
CREATE INDEX "outlook_sync_items_org_conn_idx" ON "outlook_calendar_sync_items" USING btree ("organisation_id","connection_id");--> statement-breakpoint
CREATE INDEX "outlook_sync_items_org_event_idx" ON "outlook_calendar_sync_items" USING btree ("organisation_id","calendar_event_id");--> statement-breakpoint
CREATE INDEX "outlook_sync_items_org_meeting_idx" ON "outlook_calendar_sync_items" USING btree ("organisation_id","meeting_id");--> statement-breakpoint
CREATE INDEX "outlook_sync_items_org_conn_state_idx" ON "outlook_calendar_sync_items" USING btree ("organisation_id","connection_id","sync_state");--> statement-breakpoint
CREATE INDEX "outlook_sync_runs_org_conn_started_idx" ON "outlook_calendar_sync_runs" USING btree ("organisation_id","connection_id","started_at");