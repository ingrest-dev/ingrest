import { expect, test } from "vite-plus/test";
import { ApiError } from "@/api/http";
import { fieldErrors, formErrors } from "./feedback";

const invalid = (...locations: string[]) =>
  new ApiError({
    status: 422,
    title: "Unprocessable Entity",
    errors: locations.map((location) => ({ location, message: location })),
  } as ConstructorParameters<typeof ApiError>[0]);

test("fieldErrors strips a string or a pattern prefix", () => {
  const err = invalid("body.spec.sources[2]", "body.name", "body.params.window");
  expect(Object.keys(fieldErrors(err).fields)).toEqual([
    "spec.sources[2]",
    "name",
    "params.window",
  ]);
  expect(Object.keys(fieldErrors(err, /^body\.(spec\.)?|\[\d+\]$/g).fields)).toEqual([
    "sources",
    "name",
    "params.window",
  ]);
  expect(Object.keys(fieldErrors(err, /^body\.(params\.)?/).fields)).toEqual([
    "spec.sources[2]",
    "name",
    "window",
  ]);
  expect(fieldErrors(err).message).toBe("");
});

test("formErrors moves unknown fields into the message with a pattern prefix", () => {
  const fe = formErrors(invalid("body.spec.name", "body.spec.port"), ["name"], /^body\.spec\./);
  expect(fe.fields).toEqual({ name: "body.spec.name" });
  expect(fe.message).toBe("body.spec.port");
});
