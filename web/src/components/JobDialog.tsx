import { useTranslation } from "react-i18next";
import JobLog from "@/components/JobLog";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";

type Props = {
  open: boolean;
  onOpenChange: (value: boolean) => void;
  title: string;
  hint?: string;
  jobId?: string;
  onFinished?: (status: string) => void;
};
export default function JobDialog({ open, onOpenChange, title, hint, jobId, onFinished }: Props) {
  const { t } = useTranslation();
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-[620px]">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          {hint && <DialogDescription>{hint}</DialogDescription>}
        </DialogHeader>
        <JobLog jobId={jobId} maxHeight="320px" onFinished={onFinished} />
        <DialogFooter>
          <Button
            onClick={() => {
              onOpenChange(false);
            }}
          >
            {t("common.close")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
