import type { ReactNode } from "react";
import ListCard from "@/components/ListCard";
import { cn } from "@/lib/utils";

type Props = {
  title?: ReactNode;
  description?: ReactNode;
  subgrid?: boolean;
  bodyClass?: string;
  className?: string;
  action?: ReactNode;
  children?: ReactNode;
  footer?: ReactNode;
  "data-preview"?: string;
};

export default function FormSection({
  title,
  description,
  subgrid,
  bodyClass,
  className,
  action,
  children,
  footer,
  "data-preview": preview,
}: Props) {
  return (
    <ListCard
      title={title}
      description={description}
      subgrid={subgrid}
      className={className}
      action={action}
      data-preview={preview}
    >
      <div className={cn("flex flex-col gap-4 p-4", bodyClass)}>{children}</div>
      {footer}
    </ListCard>
  );
}
