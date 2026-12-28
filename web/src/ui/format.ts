/**
 * An instant as a person reads it, in the reader's locale, or a dash. The
 * month is a word, so that day and month cannot be swapped.
 */
export function when(iso: string | null | undefined, locale?: string): string {
  if (!iso) return "—";
  return new Intl.DateTimeFormat(locale, { dateStyle: "medium", timeStyle: "short" }).format(new Date(iso));
}
