// The Clipboard API is missing on plain-http deployments, so fall back to execCommand.
export async function copyText(text: string): Promise<void> {
  if (navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return;
    } catch (error) {
      console.warn("Clipboard API failed, falling back to execCommand:", error);
    }
  }

  // An open modal dialog takes focus back from anything outside it, so copy from inside it.
  const container = [...document.querySelectorAll('[role="dialog"][data-state="open"]')].at(-1) ?? document.body;
  const focused = document.activeElement;
  const textarea = document.createElement("textarea");
  textarea.value = text;
  textarea.setAttribute("readonly", "true");
  textarea.style.position = "fixed";
  textarea.style.opacity = "0";
  textarea.style.pointerEvents = "none";
  container.appendChild(textarea);
  textarea.focus({ preventScroll: true });
  textarea.select();

  const copied = document.execCommand("copy");
  textarea.remove();
  if (focused instanceof HTMLElement) focused.focus({ preventScroll: true });

  if (!copied) {
    throw new Error("Failed to copy to clipboard");
  }
}
