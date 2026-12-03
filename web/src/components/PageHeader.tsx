import { type ReactNode } from "react";
import { Badge } from "@/components/kit/badge";
import { cn } from "@/lib/utils";

type Props = {
  title?: string;
  heading?: ReactNode;
  subtitle?: string;
  tag?: string;
  tagHref?: string;
  children?: ReactNode;
  className?: string;
};
export default function PageHeader({
  title,
  heading,
  subtitle,
  tag,
  tagHref,
  children,
  className,
}: Props) {
  return (
    <div
      className={cn("flex flex-col gap-4 lg:flex-row lg:items-end lg:justify-between", className)}
    >
      <div className="flex min-w-0 flex-col gap-1 lg:flex-1">
        <h1 className="flex items-center gap-2.5 text-2xl font-semibold tracking-tight wrap-anywhere">
          {heading ?? title}
          {tag && (
            <Badge
              variant="outline"
              render={tagHref ? <a href={tagHref} target="_blank" rel="noopener" /> : <span />}
            >
              {tag}
            </Badge>
          )}
        </h1>
        {subtitle && <p className="text-muted-foreground text-sm text-pretty">{subtitle}</p>}
      </div>
      <div className="flex flex-wrap gap-2 lg:shrink-0 lg:justify-end">{children}</div>
    </div>
  );
}
