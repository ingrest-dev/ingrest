import { expect, test } from "vite-plus/test";
import { keepOrder } from "./hooks";

const ids = (xs: { id: string }[]) => xs.map((x) => x.id);
const key = (x: { id: string }) => x.id;

test("rows keep their place while open through refreshes", () => {
  const order = ["c", "b", "a"];
  let items = [{ id: "c" }, { id: "b" }, { id: "a" }];
  expect(ids(keepOrder(items, key, order))).toEqual(["c", "b", "a"]);

  items = [{ id: "d" }, { id: "b" }, { id: "c" }, { id: "a" }];
  expect(ids(keepOrder(items, key, order))).toEqual(["c", "b", "a", "d"]);

  items = [{ id: "e" }, { id: "d" }, { id: "a" }];
  expect(ids(keepOrder(items, key, order))).toEqual(["a", "e", "d"]);

  items = [];
  expect(keepOrder(items, key, order)).toEqual([]);
});
