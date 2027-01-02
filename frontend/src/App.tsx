import { Component, type ErrorInfo, type ReactNode } from 'react';
import { BrowserRouter, Route, Routes } from 'react-router-dom';

import { ServerErrorView } from '@/components/errors/server-error-view';
import {
  ApplicantLayout,
  AuthLayout,
  KeyCustodyLayout,
  MinimalPublicLayout,
  OperatorLayout,
  PublicLayout,
  StaffLayout,
} from '@/layouts';
import { PageRefreshProvider } from '@/lib/next-navigation';
import {
  AccountSecurityPage,
  ForgotPasswordPage,
  HomeRedirectPage,
  MfaEnrolPage,
  ResetPasswordPage,
  SelectOrganisationPage,
  SignInPage,
  SignUpPage,
  TwoFactorPage,
  VerifyEmailPage,
} from '@/pages/auth';
import { OperatorBreakGlassPage, OperatorFeatureFlagsPage } from '@/pages/operator';
import { PortalApplicationPage, PortalPage } from '@/pages/portal';
import {
  AccessibilityPage,
  JoinInvitationPage,
  KeyCustodyPage,
  LandingPage,
  NotFoundPage,
  OrganisationApplyPage,
  OrganisationsPage,
  PrivacyPage,
  PublicCorrespondencePage,
  PublicFormPage,
  SupportPage,
  TermsPage,
  VerifyCodePage,
  VerifyPage,
} from '@/pages/public';
import {
  AuditPage,
  AuditReviewPage,
  ConsentsPage,
  ImportsPage,
  ReportsPage,
  RepresentativesPage,
  RightsRequestsPage,
  SettingsApiKeysPage,
  SettingsBreakGlassPage,
  SettingsCertificatePage,
  SettingsCorrespondencePage,
  SettingsEncryptionKeysPage,
  SettingsOrganisationPage,
  SettingsPeoplePage,
  SettingsRetentionPage,
  SettingsSecurityPage,
  SettingsSsoPage,
  SettingsTeamsPage,
  SettingsWebhooksPage,
} from '@/pages/staff-admin';
import {
  ApplicationDetailPage,
  ApplicationsPage,
  BoardPage,
  ClientsPage,
  DashboardPage,
  FormDetailPage,
  FormsPage,
  MeetingDetailPage,
  MeetingsPage,
  NotificationsPage,
} from '@/pages/staff-core';

class AppErrorBoundary extends Component<
  { children: ReactNode },
  { error: (Error & { digest?: string }) | null }
> {
  constructor(props: { children: ReactNode }) {
    super(props);
    this.state = { error: null };
  }

  static getDerivedStateFromError(error: Error): {
    error: Error & { digest?: string };
  } {
    return { error };
  }

  componentDidCatch(_error: Error, _info: ErrorInfo) {
    // Keep UI failure state calm and avoid leaking technical details to the screen.
  }

  render() {
    if (this.state.error) {
      return (
        <ServerErrorView
          error={this.state.error}
          retry={() => {
            this.setState({ error: null });
          }}
        />
      );
    }
    return this.props.children;
  }
}

export function App() {
  return (
    <AppErrorBoundary>
      <BrowserRouter>
        <PageRefreshProvider>
          <Routes>
            {/* Public landing shell */}
            <Route element={<PublicLayout />}>
              <Route path="/" element={<LandingPage />} />
            </Route>

            {/* Authentication shell */}
            <Route element={<AuthLayout />}>
              <Route path="/sign-in" element={<SignInPage />} />
              <Route path="/sign-in/two-factor" element={<TwoFactorPage />} />
              <Route path="/sign-up" element={<SignUpPage />} />
              <Route path="/forgot-password" element={<ForgotPasswordPage />} />
              <Route path="/reset-password" element={<ResetPasswordPage />} />
              <Route path="/verify-email" element={<VerifyEmailPage />} />
            </Route>

            {/* Applicant portal shell */}
            <Route element={<ApplicantLayout />}>
              <Route path="/portal" element={<PortalPage />} />
              <Route path="/portal/:id" element={<PortalApplicationPage />} />
            </Route>

            {/* Staff shell (enforces active org, staff MFA, and active tenant key) */}
            <Route element={<StaffLayout />}>
              <Route path="/dashboard" element={<DashboardPage />} />
              <Route path="/applications" element={<ApplicationsPage />} />
              <Route path="/applications/:id" element={<ApplicationDetailPage />} />
              <Route path="/board" element={<BoardPage />} />
              <Route path="/clients" element={<ClientsPage />} />
              <Route path="/meetings" element={<MeetingsPage />} />
              <Route path="/meetings/:id" element={<MeetingDetailPage />} />
              <Route path="/forms" element={<FormsPage />} />
              <Route path="/forms/:id" element={<FormDetailPage />} />
              <Route path="/notifications" element={<NotificationsPage />} />

              <Route path="/audit" element={<AuditPage />} />
              <Route path="/audit/review" element={<AuditReviewPage />} />
              <Route path="/consents" element={<ConsentsPage />} />
              <Route path="/imports" element={<ImportsPage />} />
              <Route path="/reports" element={<ReportsPage />} />
              <Route path="/representatives" element={<RepresentativesPage />} />
              <Route path="/rights-requests" element={<RightsRequestsPage />} />

              <Route path="/settings/api-keys" element={<SettingsApiKeysPage />} />
              <Route path="/settings/break-glass" element={<SettingsBreakGlassPage />} />
              <Route path="/settings/certificate" element={<SettingsCertificatePage />} />
              <Route
                path="/settings/correspondence"
                element={<SettingsCorrespondencePage />}
              />
              <Route
                path="/settings/organisation"
                element={<SettingsOrganisationPage />}
              />
              <Route path="/settings/people" element={<SettingsPeoplePage />} />
              <Route path="/settings/retention" element={<SettingsRetentionPage />} />
              <Route path="/settings/security" element={<SettingsSecurityPage />} />
              <Route path="/settings/sso" element={<SettingsSsoPage />} />
              <Route path="/settings/teams" element={<SettingsTeamsPage />} />
              <Route path="/settings/webhooks" element={<SettingsWebhooksPage />} />
            </Route>

            {/* Key-custody shell (stays reachable when tenant CMK is locked/unavailable) */}
            <Route element={<KeyCustodyLayout />}>
              <Route
                path="/settings/encryption-keys"
                element={<SettingsEncryptionKeysPage />}
              />
            </Route>

            {/* Platform operator shell */}
            <Route element={<OperatorLayout />}>
              <Route path="/operator/break-glass" element={<OperatorBreakGlassPage />} />
              <Route
                path="/operator/feature-flags"
                element={<OperatorFeatureFlagsPage />}
              />
            </Route>

            {/* Minimal unauthenticated tokenised capability shells */}
            <Route element={<MinimalPublicLayout />}>
              <Route path="/form/:token" element={<PublicFormPage />} />
              <Route path="/c/:token" element={<PublicCorrespondencePage />} />
            </Route>

            {/* Standalone routes */}
            <Route path="/home" element={<HomeRedirectPage />} />
            <Route path="/select-organisation" element={<SelectOrganisationPage />} />
            <Route path="/mfa/enrol" element={<MfaEnrolPage />} />
            <Route path="/account/security" element={<AccountSecurityPage />} />
            <Route path="/join/:token" element={<JoinInvitationPage />} />
            <Route path="/verify" element={<VerifyPage />} />
            <Route path="/verify/:code" element={<VerifyCodePage />} />
            <Route path="/organisations" element={<OrganisationsPage />} />
            <Route
              path="/organisations/:slug/apply"
              element={<OrganisationApplyPage />}
            />
            <Route path="/privacy" element={<PrivacyPage />} />
            <Route path="/terms" element={<TermsPage />} />
            <Route path="/accessibility" element={<AccessibilityPage />} />
            <Route path="/support" element={<SupportPage />} />
            <Route path="/key-custody" element={<KeyCustodyPage />} />

            {/* Catch-all 404 */}
            <Route path="*" element={<NotFoundPage />} />
          </Routes>
        </PageRefreshProvider>
      </BrowserRouter>
    </AppErrorBoundary>
  );
}
