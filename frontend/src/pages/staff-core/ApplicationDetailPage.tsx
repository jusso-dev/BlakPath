import { useEffect } from 'react';
import { Link, useParams } from 'react-router-dom';
import {
  ApplicationCaseWorkspace,
  type ApplicationCaseWorkspaceProps,
} from '@/components/applications/application-case-workspace';
import {
  CaseGovernanceWorkspace,
  type CaseGovernanceWorkspaceProps,
} from '@/components/applications/case-governance-workspace';
import {
  FamilyLinksPanel,
  type FamilyLinksPanelProps,
} from '@/components/applications/family-links-panel';
import {
  CertificatePanel,
  type PanelCertificate,
  type PanelDecision,
} from '@/components/certificates/certificate-panel';
import {
  CorrespondencePanel,
  type CorrespondenceCertificateOption,
  type CorrespondenceDecisionOption,
  type CorrespondenceEvidenceOption,
  type CorrespondenceLetter,
  type CorrespondenceTemplateOption,
} from '@/components/correspondence/correspondence-panel';
import { ErrorPanel } from '@/components/errors/error-panel';
import { ForbiddenNotice } from '@/components/errors/forbidden-notice';
import {
  CaseFormResponses,
  type CaseFormResponseView,
} from '@/components/forms/case-form-responses';
import { PageSkeleton } from '@/components/staff/page-skeleton';
import { Button } from '@/components/ui/button';
import { PrintButton } from '@/components/ui/print-button';
import { usePageData } from '@/lib/api';

export interface ApplicationDetailCorrespondenceData {
  allowedKinds: string[];
  canManageTemplates: boolean;
  communicationsPaused?: boolean;
  communicationsPauseReason?: string | null;
  letters: CorrespondenceLetter[];
  templates: CorrespondenceTemplateOption[];
  decisions: CorrespondenceDecisionOption[];
  evidenceRequests: CorrespondenceEvidenceOption[];
  certificates: CorrespondenceCertificateOption[];
}

export interface ApplicationDetailPageData {
  reference: string;
  workspace: ApplicationCaseWorkspaceProps;
  /** Null when the viewer holds no genealogy permission. */
  familyLinks: FamilyLinksPanelProps | null;
  governance: CaseGovernanceWorkspaceProps;
  decisions: PanelDecision[];
  certificates: PanelCertificate[];
  correspondence: ApplicationDetailCorrespondenceData;
  formResponses: CaseFormResponseView[];
}

function ApplicationUnavailable() {
  return (
    <ForbiddenNotice
      title="Application unavailable"
      backHref="/applications"
      backLabel="Return to applications"
    >
      <p>
        This application does not exist, is outside your organisation, or your role does
        not allow you to view it.
      </p>
    </ForbiddenNotice>
  );
}

/**
 * Application case workspace.
 *
 * Missing and forbidden records deliberately render the same non-committal 403
 * state so record existence is never disclosed.
 */
export function ApplicationDetailPage() {
  const { id } = useParams<{ id: string }>();
  const apiPath = id ? `/api/page-data/applications/${encodeURIComponent(id)}` : null;
  const { data, loading, error, reload } =
    usePageData<ApplicationDetailPageData>(apiPath);

  useEffect(() => {
    document.title = data?.reference
      ? `${data.reference} — Applications — BlakPath`
      : 'Application — BlakPath';
  }, [data?.reference]);

  if (!id) {
    return <ApplicationUnavailable />;
  }

  if (loading && (!data || data.workspace.applicationId !== id)) {
    return <PageSkeleton label="Loading the case workspace…" variant="detail" />;
  }

  if (error) {
    if (error.kind === 'forbidden' || error.kind === 'not_found') {
      return <ApplicationUnavailable />;
    }

    return (
      <ErrorPanel
        status={error.status > 0 ? `Error ${error.status}` : 'Connection error'}
        title="We could not load this application"
        actions={
          <Button type="button" onClick={reload}>
            Try again
          </Button>
        }
      >
        <p>{error.message}</p>
      </ErrorPanel>
    );
  }

  if (!data) {
    return <ApplicationUnavailable />;
  }

  return (
    <div className="mx-auto flex w-full max-w-6xl flex-col gap-10 px-4 py-8 sm:px-6 print:max-w-none print:gap-6 print:px-0 print:py-0">
      <header>
        <Link
          to="/applications"
          className="text-muted-foreground text-sm font-semibold underline-offset-4 hover:underline print:hidden"
        >
          Applications
        </Link>
        <div className="mt-4 flex flex-wrap items-end justify-between gap-3 print:mt-0">
          <div>
            <p className="text-muted-foreground text-sm font-medium">Case workspace</p>
            <h1 className="mt-1 text-3xl font-semibold tracking-tight">
              {data.reference}
            </h1>
          </div>
          <PrintButton label="Print case summary" />
        </div>
        <div className="border-border mt-4 hidden rounded-md border p-3 text-xs print:block">
          <p className="font-semibold">BlakPath case summary — {data.reference}</p>
          <p className="text-muted-foreground mt-1">
            This record summarises administrative work and decisions recorded by
            authorised people. BlakPath never determines Aboriginality. Handle with care:
            deceased-person names remain hidden unless revealed before printing.
          </p>
        </div>
      </header>

      <CaseFormResponses responses={data.formResponses} />

      <ApplicationCaseWorkspace
        key={`case:${data.workspace.status}`}
        {...data.workspace}
      />

      {data.familyLinks ? <FamilyLinksPanel {...data.familyLinks} /> : null}

      <CaseGovernanceWorkspace {...data.governance} />

      <CertificatePanel
        applicationId={id}
        decisions={data.decisions}
        certificates={data.certificates}
      />

      <CorrespondencePanel applicationId={id} {...data.correspondence} />
    </div>
  );
}

export default ApplicationDetailPage;
