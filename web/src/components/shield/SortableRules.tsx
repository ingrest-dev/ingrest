import { useTranslation } from "react-i18next";
import type { ReactNode } from "react";
import {
  closestCenter,
  DndContext,
  KeyboardSensor,
  PointerSensor,
  useSensor,
  useSensors,
  type DragEndEvent,
} from "@dnd-kit/core";
import { restrictToParentElement, restrictToVerticalAxis } from "@dnd-kit/modifiers";
import {
  arrayMove,
  SortableContext,
  sortableKeyboardCoordinates,
  useSortable,
  verticalListSortingStrategy,
} from "@dnd-kit/sortable";
import { CSS } from "@dnd-kit/utilities";
import { GripVertical } from "lucide-react";
import type { ShieldRuleItem } from "@/api/gen";
import ShieldRuleRow from "@/components/shield/ShieldRuleRow";
import { TableCell } from "@/components/kit/table";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";

type Props = {
  rules: ShieldRuleItem[];
  hits: (id: string) => string;
  onOpen: (rule: ShieldRuleItem) => void;
  onMove: (next: ShieldRuleItem[]) => void;
};

function reorder(rules: ShieldRuleItem[], from: string, to: string) {
  const a = rules.findIndex((r) => r.id === from);
  const b = rules.findIndex((r) => r.id === to);
  return a < 0 || b < 0 || a === b ? null : arrayMove(rules, a, b);
}

export default function SortableRules({ rules, hits, onOpen, onMove }: Props) {
  const sensors = useSensors(
    useSensor(PointerSensor, { activationConstraint: { distance: 4 } }),
    useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates }),
  );
  function end(e: DragEndEvent) {
    const next = e.over ? reorder(rules, String(e.active.id), String(e.over.id)) : null;
    if (next) onMove(next);
  }
  return (
    <DndContext
      sensors={sensors}
      collisionDetection={closestCenter}
      modifiers={[restrictToVerticalAxis, restrictToParentElement]}
      onDragEnd={end}
    >
      <SortableContext items={rules.map((r) => r.id)} strategy={verticalListSortingStrategy}>
        {rules.map((r) => (
          <SortableRule key={r.id} rule={r} hits={hits(r.id)} onOpen={() => onOpen(r)} />
        ))}
      </SortableContext>
    </DndContext>
  );
}

function SortableRule({
  rule,
  hits,
  onOpen,
}: {
  rule: ShieldRuleItem;
  hits: string;
  onOpen: () => void;
}) {
  const { t } = useTranslation();
  const {
    attributes,
    listeners,
    setNodeRef,
    setActivatorNodeRef,
    transform,
    transition,
    isDragging,
  } = useSortable({ id: rule.id });
  const grip: ReactNode = (
    <TableCell className="w-0 pr-0">
      <Button
        ref={setActivatorNodeRef}
        variant="ghost"
        size="icon-sm"
        aria-label={t("shield.reorder", { name: rule.name })}
        className="cursor-grab touch-none active:cursor-grabbing"
        onClick={(e) => e.stopPropagation()}
        {...attributes}
        {...listeners}
      >
        <GripVertical className="text-muted-foreground" />
      </Button>
    </TableCell>
  );
  return (
    <ShieldRuleRow
      ref={setNodeRef}
      rule={rule}
      hits={hits}
      onOpen={onOpen}
      lead={grip}
      style={{ transform: CSS.Translate.toString(transform), transition }}
      className={cn(isDragging && "bg-muted relative z-10")}
    />
  );
}
