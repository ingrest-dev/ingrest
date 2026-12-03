import { useTranslation } from "react-i18next";
import { Dynamic } from "@/lib/dynamic";
import { type ReactNode } from "react";
import { Fingerprint, KeyRound, ShieldCheck } from "lucide-react";
import BrandMark from "@/components/BrandMark";
import LanguageSelect from "@/components/LanguageSelect";
import { setLocale } from "@/i18n";
import { useSession } from "@/session";

type Props = {
  title: string;
  description?: string;
  children?: ReactNode;
};
export default function AuthShell({ title, description, children }: Props) {
  const { t, i18n } = useTranslation();
  const session = useSession();
  const points = [
    {
      icon: ShieldCheck,
      label: "auth.panel.twoFactor" as const,
    },
    ...(session.passkeysEnabled
      ? [
          {
            icon: Fingerprint,
            label: "auth.panel.passkeys" as const,
          },
        ]
      : []),
    {
      icon: KeyRound,
      label: "auth.panel.lockout" as const,
    },
  ];
  return (
    <main className="bg-muted flex min-h-svh items-center justify-center p-4 sm:p-6">
      <div className="bg-background grid w-full max-w-[880px] overflow-hidden rounded-xl border shadow-xs md:grid-cols-2">
        <section className="flex flex-col gap-6 px-6 py-8 sm:px-9 sm:py-10">
          <div className="flex items-center gap-2.5">
            <BrandMark size={32} />
            <span className="flex flex-col leading-tight">
              <span className="font-semibold">ingrest</span>
              <span className="text-muted-foreground font-mono text-xs">
                {t("auth.panel.kind")}
              </span>
            </span>
          </div>
          <div className="flex flex-col gap-1.5">
            <h1 className="text-2xl font-semibold tracking-tight">{title}</h1>
            {description && <p className="text-muted-foreground text-pretty">{description}</p>}
          </div>
          {children}
          <div className="text-muted-foreground mt-auto flex flex-wrap items-center justify-between gap-2 pt-2 text-xs">
            <span>{t("auth.panel.footer")}</span>
            <LanguageSelect
              aria-label={t("nav.language")}
              value={i18n.language}
              onValueChange={(v) => void setLocale(v)}
            />
          </div>
        </section>
        <aside className="border-l bg-terminal text-terminal-foreground hidden flex-col justify-between gap-5 px-9 py-10 md:flex">
          <div className="flex flex-col gap-1.5">
            <span className="font-mono text-xs text-terminal-foreground/60">ingrest</span>
            <span className="text-xl font-semibold tracking-tight text-pretty text-terminal-foreground">
              {t("auth.panel.tagline")}
            </span>
          </div>
          <ul className="flex flex-col gap-px overflow-hidden rounded-lg border border-terminal-foreground/15">
            {points.map((p) => (
              <li
                key={p.label}
                className="flex items-start gap-2.5 bg-terminal-foreground/5 px-3 py-2.5 text-xs"
              >
                <Dynamic
                  is={p.icon}
                  className="mt-px size-4 shrink-0 text-terminal-foreground/60"
                />
                <span>{t(p.label)}</span>
              </li>
            ))}
          </ul>
          <span className="text-xs text-terminal-foreground/50">{t("auth.panel.session")}</span>
        </aside>
      </div>
    </main>
  );
}
