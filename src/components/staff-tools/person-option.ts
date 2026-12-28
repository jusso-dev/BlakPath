/** Someone with an account, as a staff menu lists them. */
export interface PersonOption {
  id: string;
  name: string;
  /** Only when someone else on the list has the same name. */
  email: string | null;
}

export function accountLabel({ name, email }: PersonOption): string {
  return email ? `${name} (${email})` : name;
}
