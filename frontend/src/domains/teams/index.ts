export interface TeamRow {
  id: string;
  organisationId?: string;
  slug: string;
  name: string;
  description?: string | null;
  createdAt?: string | Date;
  updatedAt?: string | Date;
}

export interface GroupRow {
  id: string;
  organisationId?: string;
  teamId?: string | null;
  slug: string;
  name: string;
  description?: string | null;
  createdAt?: string | Date;
  updatedAt?: string | Date;
}

export interface ClientRow {
  id: string;
  organisationId?: string;
  displayName: string;
  contactEmail: string | null;
  contactPhone: string | null;
  linkedUserId?: string | null;
  assignedTeamId: string | null;
  createdAt?: string | Date;
  updatedAt?: string | Date;
}

/** Active staff member an administrator or intake officer may pick. */
export interface StaffOption {
  userId: string;
  name: string;
  email: string;
}

export interface TeamMemberView {
  teamId: string;
  userId: string;
  role: string;
  name: string;
  email: string;
}

export interface GroupMemberView {
  groupId: string;
  userId: string;
  name: string;
  email: string;
}
