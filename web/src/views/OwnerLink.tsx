import { useCallback, useEffect, useRef, useState } from "react";
import { ApiError, type UltronAdapter } from "../api/adapter";
import { NotYours } from "../board/Command";
import { href, navigate, replaceRoute } from "../lib/router";
import { askOwner } from "../state/owner";
import { Button } from "../ui";
import "./Login.css";

type Said = "trading" | "refused" | "many" | "away";

/** `#/owner/<code>`, the link of `ultron board open`: trades the code, then goes to the Kanban. */
export function OwnerLink({ adapter, code, onOwner }: { adapter: UltronAdapter; code: string | null; onOwner: () => void }) {
  const [said, setSaid] = useState<Said>(code ? "trading" : "refused");
  const held = useRef<string | null>(null);
  const trade = useCallback(async () => {
    setSaid("trading");
    try {
      try {
        await adapter.openOwner(held.current ?? "");
      } catch (e) {
        // A second try of a code that did arrive, or an old link in a browser that is his already.
        if (!(e instanceof ApiError && e.status === 401) || !(await askOwner(adapter)).owner) throw e;
      }
      onOwner();
      replaceRoute(href.kanban);
    } catch (e) {
      setSaid(!(e instanceof ApiError) || e.status >= 500 ? "away" : e.status === 429 ? "many" : "refused");
    }
  }, [adapter, onOwner]);
  useEffect(() => {
    if (!code || held.current === code) return; // a code is good for one use
    held.current = code;
    replaceRoute(href.owner); // out of the address before anything else
    void Promise.resolve().then(trade);
  }, [code, trade]);

  return (
    <main id="main-content" className="ds login">
      <div className="login-form">
        <h1>Open the board</h1>
        {said === "trading" ? (
          <p className="muted" role="status">Asking Ultron…</p>
        ) : said === "away" ? (
          <>
            <p className="login-expired" role="alert">Ultron did not answer. The link may still be good.</p>
            <Button variant="primary" onClick={() => void trade()}>Try again</Button>
          </>
        ) : (
          <>
            <p className="login-expired" role="alert">{said === "many" ? "Too many wrong links. Wait a minute, then open the board again." : "This link does not work: it was used, it is older than 5 minutes, or it was cut."}</p>
            <NotYours to="For a new one" />
            <Button onClick={() => navigate(href.kanban)}>Go to the Kanban</Button>
          </>
        )}
      </div>
    </main>
  );
}
