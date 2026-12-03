import { useTranslation } from "react-i18next";
import { ChevronLeft, ChevronRight } from "lucide-react";
import { Button } from "@/components/ui/button";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";

const pageSizes = [100, 200, 500, 1000] as const;
export type PageSize = (typeof pageSizes)[number];

const SIZE_KEY = "ingrest.files.pageSize";

export function storedPageSize(): PageSize {
  try {
    const n = Number(localStorage.getItem(SIZE_KEY));
    return pageSizes.find((s) => s === n) ?? pageSizes[0];
  } catch {
    return pageSizes[0];
  }
}

export function storePageSize(size: PageSize) {
  try {
    localStorage.setItem(SIZE_KEY, String(size));
  } catch {
    return;
  }
}

export function lastPage(total: number, size: number) {
  return Math.max(0, Math.ceil(total / size) - 1);
}

type Props = {
  total: number;
  page: number;
  size: PageSize;
  onPage: (page: number) => void;
  onSize: (size: PageSize) => void;
};

export default function FilePager({ total, page, size, onPage, onSize }: Props) {
  const { t } = useTranslation();
  const last = lastPage(total, size);
  const from = total ? page * size + 1 : 0;
  const to = Math.min(total, (page + 1) * size);
  return (
    <div data-slot="file-pager" className="flex items-center gap-1.5">
      {total > size && (
        <>
          <span className="tabular-nums">{t("files.pager.range", { from, to, total })}</span>
          <Button
            variant="ghost"
            size="icon-xs"
            aria-label={t("files.pager.prev")}
            disabled={page <= 0}
            onClick={() => onPage(page - 1)}
          >
            <ChevronLeft />
          </Button>
          <Button
            variant="ghost"
            size="icon-xs"
            aria-label={t("files.pager.next")}
            disabled={page >= last}
            onClick={() => onPage(page + 1)}
          >
            <ChevronRight />
          </Button>
        </>
      )}
      {total > pageSizes[0] && (
        <Select value={String(size)} onValueChange={(v) => onSize(Number(v) as PageSize)}>
          <SelectTrigger aria-label={t("files.pager.size")} className="w-[132px]">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {pageSizes.map((s) => (
              <SelectItem key={s} value={String(s)}>
                {t("files.pager.perPage", { n: s })}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      )}
    </div>
  );
}
