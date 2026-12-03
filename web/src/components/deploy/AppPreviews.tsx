import { useTranslation } from "react-i18next";
import { RouterLink } from "@/lib/nav";
import { GitPullRequest } from "lucide-react";
import type { App } from "@/api/gen";
import FormSection from "@/components/FormSection";
import ListCard from "@/components/ListCard";
import StatusDot from "@/components/StatusDot";
import { appTones } from "@/components/deploy/app";
import PreviewFields from "@/components/deploy/fields/PreviewFields";

type Props = {
  previews: App[];
};
export default function AppPreviews({ previews }: Props) {
  const { t } = useTranslation();
  return (
    <>
      {previews.length > 0 && (
        <ListCard title={t("deploy.overview.previewApps")}>
          <div className="divide-y">
            {previews.map((p) => (
              <RouterLink
                key={p.id}
                to={`/deploy/${p.id}`}
                className="hover:bg-muted/40 flex items-center gap-3 px-4 py-2.5"
              >
                <GitPullRequest className="text-muted-foreground size-4 shrink-0" />
                <span className="flex min-w-0 flex-1 flex-col">
                  <span className="truncate text-sm font-medium">
                    #{p.preview?.number} {p.preview?.title}
                  </span>
                  <span className="text-muted-foreground truncate font-mono text-xs">
                    {[p.preview?.branch, p.spec.run.domain].filter(Boolean).join(" · ")}
                  </span>
                </span>
                <span className="flex shrink-0 items-center gap-1.5 text-xs">
                  <StatusDot tone={appTones[p.status]} />
                  {t(`deploy.status.${p.status}`)}
                </span>
              </RouterLink>
            ))}
          </div>
        </ListCard>
      )}
      <FormSection title={t("deploy.sections.previews")}>
        <PreviewFields />
      </FormSection>
    </>
  );
}
