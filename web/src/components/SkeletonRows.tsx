import { Skeleton } from "@/components/ui/skeleton";
import { cn } from "@/lib/utils";

type Props = {
  count?: number;
  className?: string;
  row?: string;
};

export default function SkeletonRows({ count = 3, className, row = "h-10" }: Props) {
  return (
    <div data-slot="skeleton-rows" className={cn("flex flex-col gap-2", className)}>
      {Array.from({ length: count }, (_, i) => (
        <Skeleton key={i} className={row} />
      ))}
    </div>
  );
}
