import { useLang, useT } from "../i18n";

/** dayKey is the local day a unix time falls on, to group rows by. */
export function dayKey(time: number): string {
  const d = new Date(time * 1000);
  return `${d.getFullYear()}-${d.getMonth()}-${d.getDate()}`;
}

/** useDayLabel is a local day's heading: today, yesterday, a date this year, or one of another. */
export function useDayLabel() {
  const t = useT();
  const { lang } = useLang();
  return (time: number, now: number) => {
    const d = new Date(time * 1000);
    const today = new Date(now);
    const yesterday = new Date(now - 86_400_000);
    const same = (a: Date, b: Date) =>
      a.getFullYear() === b.getFullYear() && a.getMonth() === b.getMonth() && a.getDate() === b.getDate();
    return same(d, today)
      ? t("wallet.history.today")
      : same(d, yesterday)
        ? t("wallet.history.yesterday")
        : d.toLocaleDateString(lang, {
            weekday: "long",
            month: "long",
            day: "numeric",
            ...(d.getFullYear() === today.getFullYear() ? {} : { year: "numeric" }),
          });
  };
}
