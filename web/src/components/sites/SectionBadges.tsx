import { useTranslation } from "react-i18next";
import { Badge } from "@/components/kit/badge";
import type { Section } from "./editor";

type Props = { sections: Section[] };
export default function SectionBadges({ sections }: Props) {
  const { t } = useTranslation();
  return (
    <div className="flex flex-wrap gap-1.5">
      {sections.map((sec) => (
        <Badge key={sec} variant="secondary">
          {t(`sites.sections.${sec}`)}
        </Badge>
      ))}
    </div>
  );
}
