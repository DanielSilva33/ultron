/** Runs `fn` every `ms` while the tab is visible. A tab that comes back after a missed turn runs it at once. */
export function everyVisible(fn: () => void, ms: number): () => void {
  let timer: ReturnType<typeof setInterval> | null = null;
  let last = Date.now();
  const run = () => {
    last = Date.now();
    fn();
  };
  const sync = () => {
    if (document.visibilityState === "hidden") {
      if (timer !== null) clearInterval(timer);
      timer = null;
      return;
    }
    if (timer !== null) return;
    if (Date.now() - last >= ms) run();
    timer = setInterval(run, ms);
  };
  sync();
  document.addEventListener("visibilitychange", sync);
  return () => {
    document.removeEventListener("visibilitychange", sync);
    if (timer !== null) clearInterval(timer);
  };
}
