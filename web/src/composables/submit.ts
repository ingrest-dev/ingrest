import { useState } from "react";
import { fieldErrors, formErrors } from "@/composables/feedback";
import { isSudoCanceled } from "@/composables/sudo";

type Options = {
  known?: string[];
  prefix?: string | RegExp;
};

export function useSubmit({ known, prefix }: Options = {}) {
  const [busy, setBusy] = useState(false);
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [message, setMessage] = useState("");

  function clear() {
    setErrors({});
    setMessage("");
  }

  function fail(e: unknown) {
    const fe = known ? formErrors(e, known, prefix) : fieldErrors(e, prefix);
    setErrors(fe.fields);
    setMessage(fe.message);
  }

  async function run(work: () => Promise<unknown>, handle?: (e: unknown) => boolean | void) {
    setBusy(true);
    clear();
    try {
      await work();
      return true;
    } catch (e) {
      if (!isSudoCanceled(e) && handle?.(e) !== true) fail(e);
      return false;
    } finally {
      setBusy(false);
    }
  }

  return { busy, errors, message, run, fail, clear, setErrors, setMessage };
}
