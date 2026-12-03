import { useState } from "react";
import { notifyError } from "@/composables/feedback";
import { isSudoCanceled } from "@/composables/sudo";

type Options<R, A extends unknown[], T> = {
  check: (...args: A) => Promise<R | null>;
  apply: (review: R) => Promise<T>;
  applied?: (result: T, review: R) => Promise<void> | void;
  failed: (e: unknown) => void;
  matches?: (review: R) => boolean;
};

export function useDiffReview<R extends object, A extends unknown[] = [], T = unknown>(
  options: Options<R, A, T>,
) {
  const [checked, setReview] = useState<R | null>(null);
  const [busy, setBusy] = useState<"" | "check" | "apply">("");
  const review = checked && (options.matches?.(checked) ?? true) ? checked : null;
  if (checked && !review) setReview(null);

  async function check(...args: A) {
    setBusy("check");
    try {
      setReview(await options.check(...args));
    } catch (e) {
      if (!isSudoCanceled(e)) options.failed(e);
    } finally {
      setBusy("");
    }
  }

  async function apply() {
    if (!review) return;
    setBusy("apply");
    let result: T;
    try {
      result = await options.apply(review);
    } catch (e) {
      setBusy("");
      if (isSudoCanceled(e)) return;
      setReview(null);
      options.failed(e);
      return;
    }
    setReview(null);
    try {
      await options.applied?.(result, review);
    } catch (e) {
      notifyError(e);
    } finally {
      setBusy("");
    }
  }

  const close = () => setReview(null);

  return {
    review,
    busy,
    check,
    apply,
    close,
    dialog: {
      open: !!review,
      onOpenChange: (v: boolean) => {
        if (!v && busy !== "apply") close();
      },
      diff: review && "diff" in review && typeof review.diff === "string" ? review.diff : undefined,
      busy: busy === "apply",
      onConfirm: () => void apply(),
    },
  };
}
