import { expect, test } from "vite-plus/test";
import { storedEnvInput, type StoredEnvRow } from "./storedEnv";

const secret: StoredEnvRow = { key: "S", value: "", secret: true, stored: true };
const plain: StoredEnvRow = { key: "P", value: "1", secret: false, stored: false };

test("an untouched secret goes out without a value", () => {
  expect(storedEnvInput([secret])).toEqual([{ key: "S", secret: true }]);
});

test("turning a secret plain with no value asks the server to refuse", () => {
  expect(storedEnvInput([{ ...secret, secret: false }])).toEqual([{ key: "S", secret: false }]);
});

test("a new value replaces a secret, plain or not", () => {
  expect(storedEnvInput([{ ...secret, secret: false, value: "x" }])).toEqual([
    { key: "S", value: "x", secret: false },
  ]);
});

test("clearing a plain variable sends the empty value", () => {
  expect(storedEnvInput([{ ...plain, value: "" }])).toEqual([
    { key: "P", value: "", secret: false },
  ]);
});

test("rows without a key are dropped and keys are trimmed", () => {
  expect(
    storedEnvInput([
      { ...plain, key: " " },
      { ...plain, key: " A " },
    ]),
  ).toEqual([{ key: "A", value: "1", secret: false }]);
});
