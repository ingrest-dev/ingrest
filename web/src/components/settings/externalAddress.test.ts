import { expect, it } from "vite-plus/test";
import {
  isPublicIPv4,
  mainAddress,
  needsExternalAddress,
  suggestedAddress,
  urlOnPort,
} from "./externalAddress";

it("tells public IPv4 addresses from private and reserved ones", () => {
  for (const ip of [
    "9.9.9.9",
    "100.63.0.1",
    "100.128.0.1",
    "172.15.0.1",
    "172.32.0.1",
    "11.0.0.1",
    "198.51.44.10",
  ])
    expect(isPublicIPv4(ip), ip).toBe(true);
  for (const ip of [
    "10.0.0.1",
    "100.64.0.1",
    "100.127.255.1",
    "127.0.0.1",
    "169.254.1.1",
    "172.16.0.1",
    "172.31.0.1",
    "192.168.0.130",
    "198.51.100.7",
    "198.18.0.1",
    "192.88.99.1",
    "224.0.0.1",
    "255.255.255.255",
    "9.9.9.999",
    "2606:4700::1",
    "example.com",
    "",
    undefined,
  ])
    expect(isPublicIPv4(ip), ip).toBe(false);
});

it("shows the external address first, then a public one, then the first private one", () => {
  const lan = { addr: "192.168.0.130", v6: false };
  const wan = { addr: "9.9.9.9", v6: false };
  const v6 = { addr: "2606:4700::1", v6: true };
  expect(mainAddress([v6, lan])).toBe("192.168.0.130");
  expect(mainAddress([v6, lan, wan])).toBe("9.9.9.9");
  expect(mainAddress([v6, lan], "8.8.8.8")).toBe("8.8.8.8");
  expect(mainAddress([v6])).toBeUndefined();
});

it("suggests the address the node connects from, else what the server found", () => {
  const nat = { behind_nat: true, dismissed: false };
  expect(suggestedAddress({ ...nat, suggested: "8.8.8.8" }, "9.9.9.9")).toBe("9.9.9.9");
  expect(suggestedAddress({ ...nat, suggested: "8.8.8.8" }, "192.168.0.10")).toBe("8.8.8.8");
  expect(suggestedAddress(nat)).toBe("");
  expect(suggestedAddress({ ...nat, address: "1.1.1.1" }, "9.9.9.9")).toBe("");
  expect(suggestedAddress({ behind_nat: false, dismissed: false }, "9.9.9.9")).toBe("");
  expect(suggestedAddress(undefined, "9.9.9.9")).toBe("");
});

it("asks for the address only behind NAT, until it is set or dismissed", () => {
  const nat = { behind_nat: true, dismissed: false };
  expect(needsExternalAddress(nat)).toBe(true);
  expect(needsExternalAddress({ ...nat, dismissed: true })).toBe(false);
  expect(needsExternalAddress({ ...nat, address: "9.9.9.9" })).toBe(false);
  expect(needsExternalAddress({ behind_nat: false, dismissed: false })).toBe(false);
  expect(needsExternalAddress(undefined)).toBe(false);
});

it("keeps the browser on the host it uses after a port change", () => {
  const urls = [
    "https://p.example.com/x",
    "https://9.9.9.9:25000/x",
    "https://192.168.0.130:25000/x",
    "https://[2606:4700::1]:25000/x",
  ];
  expect(urlOnPort(urls, 25000, "192.168.0.130")).toBe(urls[2]);
  expect(urlOnPort(urls, 25000, "[2606:4700::1]")).toBe(urls[3]);
  expect(urlOnPort(urls, 25000, "p.example.com")).toBe(urls[1]);
  expect(urlOnPort(urls, 26000, "192.168.0.130")).toBeUndefined();
});
