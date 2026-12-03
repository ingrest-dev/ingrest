import { expect, vi } from "vite-plus/test";

export async function settled(save: () => HTMLButtonElement) {
  await vi.waitFor(() => {
    expect(save().disabled).toBe(true);
    expect(save().querySelector("[role=status]"), "the save is still running").toBeNull();
  });
}

export async function ready(save: () => HTMLButtonElement) {
  await vi.waitFor(() => {
    expect(save().disabled).toBe(false);
    expect(save().querySelector("[role=status]"), "the save is still running").toBeNull();
  });
}
