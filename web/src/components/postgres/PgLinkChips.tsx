import { RouterLink } from "@/lib/nav";
import { Dynamic } from "@/lib/dynamic";
import { Archive, LibraryBig } from "lucide-react";
import type { PgLink } from "@/api/gen";
import { linkTo } from "./pg";

type Props = {
  links: PgLink[];
};
export default function PgLinkChips({ links }: Props) {
  const icons = {
    library: LibraryBig,
    backup: Archive,
  };
  return (
    <div className="flex max-w-[240px] flex-wrap gap-1">
      {links.map((l) => (
        <RouterLink
          key={l.kind + l.id}
          to={linkTo(l)}
          title={l.role ? `${l.name} · ${l.role}` : l.name}
          className="bg-muted text-foreground/80 hover:text-foreground inline-flex h-5 max-w-full items-center gap-1 rounded px-1.5 text-xs"
        >
          <Dynamic is={icons[l.kind]} className="size-3 shrink-0" />
          <span className="truncate">{l.name}</span>
        </RouterLink>
      ))}
      {!links.length ? <span className="text-muted-foreground/70">—</span> : null}
    </div>
  );
}
