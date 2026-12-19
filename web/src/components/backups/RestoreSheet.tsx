import { useState } from "react";
import { Sheet, SheetContent } from "@/components/kit/sheet";
import RestoreView, { type RestoreStart } from "./RestoreView";

type Props = {
  open: boolean;
  onOpenChange: (value: boolean) => void;
  start: RestoreStart | null;
};
export default function RestoreSheet({ open, onOpenChange, start }: Props) {
  const [kept, setKept] = useState(start);
  if (start && start !== kept) setKept(start);
  const [round, setRound] = useState(0);
  const [wasOpen, setWasOpen] = useState(open);
  if (open !== wasOpen) {
    setWasOpen(open);
    if (open) setRound(round + 1);
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="md">
        {kept ? <RestoreView key={round} {...kept} onClose={() => onOpenChange(false)} /> : null}
      </SheetContent>
    </Sheet>
  );
}
