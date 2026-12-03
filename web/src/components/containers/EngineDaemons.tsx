import { Fragment } from "react";
import { useQuery } from "@tanstack/react-query";
import EngineDaemonCard from "@/components/containers/EngineDaemonCard";
import EngineLocationCard from "@/components/containers/EngineLocationCard";
import { ErrorAlert } from "@/components/kit/alert";
import { Skeleton } from "@/components/ui/skeleton";
import { describeError } from "@/composables/feedback";
import { queries } from "@/queries";

type Props = Record<string, never>;
export default function EngineDaemons(_props: Props) {
  const engines = useQuery(queries.engineConfigs());
  const installed = (engines.data ?? []).filter((c) => c.installed);
  return (
    <>
      {engines.isError ? (
        <ErrorAlert>{describeError(engines.error)}</ErrorAlert>
      ) : (
        engines.isPending && <Skeleton className="h-96 rounded-lg" />
      )}
      {installed.map((c) => (
        <Fragment key={c.kind}>
          <EngineLocationCard config={c} />
          <EngineDaemonCard config={c} />
        </Fragment>
      ))}
    </>
  );
}
