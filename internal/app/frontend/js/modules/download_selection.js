/**
 * Decides what the selection Download button does.
 *
 * A single selected file downloads directly. A folder, or two or more
 * entries, streams through the batch archive endpoint.
 */
export function downloadTarget(selectedEntries, can) {
  const entries = selectedEntries || [];
  if (!entries.length) {
    return null;
  }
  if (entries.length === 1 && entries[0].type === "file") {
    return can("download")
      ? { kind: "file", path: entries[0].path }
      : null;
  }
  // The archive endpoint requires download in addition to batchdownload.
  if (!can("download") || !can("batchdownload")) {
    return null;
  }
  return { kind: "archive", paths: entries.map((entry) => entry.path) };
}
