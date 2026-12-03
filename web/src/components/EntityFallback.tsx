import type { ElementType } from "react";
import type { To } from "@/lib/nav";
import { Dynamic } from "@/lib/dynamic";
import { ErrorAlert } from "@/components/kit/alert";
import { LinkButton } from "@/components/kit/link-button";
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty";
import { Skeleton } from "@/components/ui/skeleton";

type Props =
  | { kind: "loading" }
  | { kind: "error"; message: string }
  | {
      kind: "missing";
      icon: ElementType;
      title: string;
      hint?: string;
      back: { label: string; to: To };
    };
export default function EntityFallback(props: Props) {
  return (
    <div data-slot="entity-fallback" className="flex flex-col gap-4 p-4 md:p-6 lg:p-8">
      {props.kind === "loading" ? (
        <>
          <Skeleton className="h-10 w-64" />
          <Skeleton className="h-64" />
        </>
      ) : props.kind === "error" ? (
        <ErrorAlert>{props.message}</ErrorAlert>
      ) : (
        <Empty className="border">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <Dynamic is={props.icon} />
            </EmptyMedia>
            <EmptyTitle>{props.title}</EmptyTitle>
            {props.hint && <EmptyDescription>{props.hint}</EmptyDescription>}
          </EmptyHeader>
          <EmptyContent>
            <LinkButton variant="outline" to={props.back.to}>
              {props.back.label}
            </LinkButton>
          </EmptyContent>
        </Empty>
      )}
    </div>
  );
}
