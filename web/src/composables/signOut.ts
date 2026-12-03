import { stopRealtime } from "@/composables/realtime";
import { signedOut } from "@/session";

export function endSession(go: (path: string) => unknown) {
  stopRealtime();
  signedOut();
  void go("/login");
}
