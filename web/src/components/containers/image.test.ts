import { describe, expect, it } from "vite-plus/test";
import { imageParts, imageRef, shortImageId } from "./image";

const digest = "sha256:b059f8d7226d0b326bc871af489a5dddf65e36af4d20d14251b072974d9ee87c";

describe("imageRef", () => {
  it("drops the digest and keeps the tag", () => {
    expect(imageRef(`docker.io/moby/buildkit:v0.34.0@${digest}`)).toBe(
      "docker.io/moby/buildkit:v0.34.0",
    );
  });

  it("leaves other references alone", () => {
    expect(imageRef("nginx:1.27")).toBe("nginx:1.27");
    expect(imageRef("registry.local:5000/app")).toBe("registry.local:5000/app");
  });
});

describe("shortImageId", () => {
  it("has no algorithm prefix", () => {
    expect(shortImageId(digest)).toBe("b059f8d7226d");
    expect(shortImageId("b059f8d7226d0b32")).toBe("b059f8d7226d");
  });
});

describe("imageParts", () => {
  it("splits a tagged image", () => {
    expect(imageParts("ghcr.io/acme/app:1.2")).toEqual({
      prefix: "ghcr.io/acme/",
      name: "app",
      version: "1.2",
    });
  });

  it("does not take a registry port for a tag", () => {
    expect(imageParts("registry.local:5000/app")).toEqual({
      prefix: "registry.local:5000/",
      name: "app",
      version: "",
    });
  });

  it("takes the version of a pinned image from a container using it", () => {
    expect(
      imageParts(`moby/buildkit@${digest}`, [`docker.io/moby/buildkit:v0.34.0@${digest}`]),
    ).toEqual({ prefix: "moby/", name: "buildkit", version: "v0.34.0" });
  });

  it("shows a pinned image with no container as a bare name", () => {
    expect(imageParts(`moby/buildkit@${digest}`)).toEqual({
      prefix: "moby/",
      name: "buildkit",
      version: "",
    });
  });

  it("ignores containers of another image", () => {
    expect(
      imageParts(`moby/buildkit@${digest}`, ["moby/other:1", "xmoby/buildkit:2"]).version,
    ).toBe("");
  });
});
