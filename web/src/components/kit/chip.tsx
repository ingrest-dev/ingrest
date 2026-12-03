import { Button } from "@/components/ui/button";

type Props = Omit<React.ComponentProps<typeof Button>, "size"> & { selected?: boolean };

function Chip({ selected, variant, ...props }: Props) {
  return (
    <Button
      type="button"
      data-chip=""
      size="xs"
      variant={variant ?? (selected ? "default" : "outline")}
      aria-pressed={selected}
      {...props}
    />
  );
}

export { Chip };
