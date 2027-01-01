import { Loan } from './types';

/** How many days before the due date a member is written to. */
export const REMIND_DAYS = 14;

/** Picks the loans that need a reminder today. */
export function dueSoon(loans: Loan[], today: Date): Loan[] {
  const horizon = today.getTime() + REMIND_DAYS * 86_400_000;
  return loans.filter((l) => !l.returned && l.due.getTime() <= horizon);
}

/** Writes the text of the reminder mail; it never names other members. */
export function reminderText(loan: Loan): string {
  return `Your seed packet ${loan.packet} is due on ${loan.due.toDateString()}.`;
}
