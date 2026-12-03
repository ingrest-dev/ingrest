export function imageRef(image: string) {
  return image.split("@")[0] ?? image;
}

export function shortImageId(id: string) {
  return id.replace("sha256:", "").slice(0, 12);
}

function tagOf(ref: string) {
  const at = ref.lastIndexOf(":");
  return at > ref.lastIndexOf("/")
    ? { repo: ref.slice(0, at), tag: ref.slice(at + 1) }
    : { repo: ref, tag: "" };
}

function pinnedTag(repo: string, usedBy: string[]) {
  for (const image of usedBy) {
    const found = tagOf(imageRef(image));
    if (found.tag && (found.repo === repo || found.repo.endsWith(`/${repo}`))) return found.tag;
  }
  return "";
}

export function imageParts(name: string, usedBy: string[] = []) {
  const pinned = name.includes("@");
  const { repo, tag } = tagOf(imageRef(name));
  const slash = repo.lastIndexOf("/");
  return {
    prefix: repo.slice(0, slash + 1),
    name: repo.slice(slash + 1),
    version: pinned ? pinnedTag(repo, usedBy) : tag,
  };
}
