/**
 * Copying text to the clipboard.
 *
 * The Clipboard API needs a secure context and a user gesture; an installation
 * reached over plain HTTP does not have the first. A detached textarea with
 * `execCommand("copy")` still works there, which matters more than using only
 * the modern API: a share link that cannot be copied is not shared.
 */

/** Copies text, reporting whether it worked. */
export async function copyText(text) {
  if (!text) {
    return false;
  }
  if (navigator.clipboard && navigator.clipboard.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch (err) {
      // Fall through to the older path: permission denied, insecure origin
      // or a browser that exposes the API but refuses outside HTTPS.
    }
  }
  try {
    const area = document.createElement("textarea");
    area.value = text;
    area.setAttribute("readonly", "");
    area.style.position = "fixed";
    area.style.top = "-1000px";
    area.style.opacity = "0";
    document.body.append(area);
    area.select();
    const copied = document.execCommand("copy");
    area.remove();
    return copied;
  } catch (err) {
    return false;
  }
}
