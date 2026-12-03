import { createContext, useEffect, useRef, type ReactNode } from "react";
import { ChevronLeft } from "lucide-react";
import { RouterLink, type To } from "@/lib/nav";

export const EntityColumnContext = createContext(false);

type Props = {
  back: { label: string; to: To };
  switcher?: ReactNode;
  nav: ReactNode;
  section?: string;
  children: ReactNode;
};
export default function EntityLayout({ back, switcher, nav, section, children }: Props) {
  const root = useRef<HTMLDivElement>(null);
  const main = useRef<HTMLElement>(null);
  useEffect(() => {
    const el = main.current;
    if (!el || el.dataset.section === section) return;
    if (el.dataset.section !== undefined) {
      el.scrollTo({ top: 0 });
      root.current?.scrollTo({ top: 0 });
    }
    el.dataset.section = section ?? "";
  }, [section]);
  return (
    <div
      ref={root}
      data-slot="entity-layout"
      className="flex min-h-0 flex-1 scroll-py-1 flex-col overflow-y-auto md:flex-row md:overflow-hidden"
    >
      <aside
        data-slot="entity-column"
        className="flex shrink-0 flex-col gap-3 border-b px-4 pt-4 pb-3 md:w-[248px] md:overflow-y-auto md:border-r md:border-b-0 md:px-3 md:py-5"
      >
        <RouterLink
          to={back.to}
          className="text-muted-foreground hover:bg-muted hover:text-foreground focus-visible:ring-ring/50 -ml-1 inline-flex h-7 w-fit items-center gap-1 rounded-md px-1.5 text-sm outline-none focus-visible:ring-3 [&_svg]:size-4"
        >
          <ChevronLeft />
          {back.label}
        </RouterLink>
        {switcher}
        <EntityColumnContext value={true}>{nav}</EntityColumnContext>
      </aside>
      <main
        ref={main}
        className="page flex min-w-0 flex-1 flex-col gap-6 p-4 pb-[calc(1rem+var(--bottom-nav,0px))] md:overflow-y-auto md:p-6 lg:p-8"
      >
        {children}
      </main>
    </div>
  );
}
