import { fetchAccountResource } from "#lib/api";

export interface S3Object { key: string; size: number; lastModified: string; etag: string }
export interface S3Listing { prefixes: string[]; objects: S3Object[]; truncated: boolean }
export interface S3ObjectHead { contentType: string; contentLength: number; etag: string; lastModified: string }

export const MAX_TEXT_PREVIEW_BYTES = 256 * 1024;
export const MAX_IMAGE_PREVIEW_BYTES = 5 * 1024 * 1024;

export const objectPath = (bucket: string, key = "") =>
  `/_s3/${encodeURIComponent(bucket)}${key ? `/${key.split("/").map(encodeURIComponent).join("/")}` : ""}`;

async function s3Req(path: string, init: RequestInit | undefined, errPrefix: string): Promise<Response> {
  const resp = await fetchAccountResource(path, init);
  if (!resp.ok) throw new Error(`${errPrefix}HTTP ${resp.status}`);
  return resp;
}

export async function listObjects(bucket: string, prefix: string, signal?: AbortSignal): Promise<S3Listing> {
  const qs = new URLSearchParams({ "list-type": "2", delimiter: "/", "max-keys": "1000", ...(prefix ? { prefix } : {}) });
  const resp = await s3Req(`${objectPath(bucket)}?${qs}`, { signal }, "List failed: ");
  const xml = new DOMParser().parseFromString(await resp.text(), "text/xml");
  const text = (el: Element, tag: string) => el.getElementsByTagName(tag)[0]?.textContent ?? "";
  return {
    prefixes: Array.from(xml.getElementsByTagName("CommonPrefixes")).map((p) => text(p, "Prefix")),
    objects: Array.from(xml.getElementsByTagName("Contents"))
      .map((c) => ({ key: text(c, "Key"), size: parseInt(text(c, "Size") || "0", 10), lastModified: text(c, "LastModified"), etag: text(c, "ETag").replaceAll('"', "") }))
      .filter((o) => o.key !== prefix),
    truncated: xml.getElementsByTagName("IsTruncated")[0]?.textContent === "true",
  };
}

export async function headObject(bucket: string, key: string, signal?: AbortSignal): Promise<S3ObjectHead> {
  const resp = await s3Req(objectPath(bucket, key), { method: "HEAD", signal }, "");
  return {
    contentType: resp.headers.get("content-type") ?? "application/octet-stream",
    contentLength: parseInt(resp.headers.get("content-length") ?? "0", 10) || 0,
    etag: (resp.headers.get("etag") ?? "").replaceAll('"', ""),
    lastModified: resp.headers.get("last-modified") ?? "",
  };
}

export const getObject = (bucket: string, key: string, signal?: AbortSignal) => s3Req(objectPath(bucket, key), { signal }, "");
export const putObject = async (bucket: string, key: string, file: File) => {
  await s3Req(objectPath(bucket, key), { method: "PUT", headers: { "content-type": file.type || "application/octet-stream" }, body: file }, "Upload failed: ");
};
export const deleteObject = async (bucket: string, key: string) => {
  await s3Req(objectPath(bucket, key), { method: "DELETE" }, "Delete failed: ");
};

export const isImage = (ct: string) => ct.startsWith("image/") && ct !== "image/svg+xml";
export const isText = (ct: string) => {
  const t = ct.toLowerCase();
  return t.startsWith("text/") || ["json", "xml", "javascript", "typescript", "yaml", "yml", "svg", "csv", "toml"].some((m) => t.includes(m));
};
export const leafName = (keyOrPrefix: string, parent: string) => keyOrPrefix.slice(parent.length) || keyOrPrefix;
