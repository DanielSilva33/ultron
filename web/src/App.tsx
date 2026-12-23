import { useCallback, useMemo, useState } from "react";
import { createAdapter, isMock, signedIn, tokens } from "./api";
import type { TokenKind } from "./api/token";
import { BoardView } from "./board/BoardView";
import { Shell } from "./components/Shell";
import { useRoute, href } from "./lib/router";
import { clearDrafts } from "./state/drafts";
import { LiveProvider } from "./state/live";
import { Login } from "./views/Login";
import { Overview } from "./views/Overview";
import { OwnerLink } from "./views/OwnerLink";
import { Persona } from "./views/Persona";
import { ProjectDetail } from "./views/ProjectDetail";
import { Runs } from "./views/Runs";

export function App() {
  const route = useRoute();
  const [authed, setAuthed] = useState(signedIn);
  const [expired, setExpired] = useState<TokenKind | null>(null);
  const onUnauthorized = useCallback((by: TokenKind) => {
    if (signedIn()) return; // the other token still reads
    setExpired(by);
    setAuthed(false);
  }, []);
  const adapter = useMemo(() => createAdapter(onUnauthorized), [onUnauthorized]);
  const enter = useCallback(() => {
    setExpired(null);
    setAuthed(true);
  }, []);

  if (route.name === "owner") return <OwnerLink adapter={adapter} code={route.code} onOwner={enter} />;
  if (!authed) return <Login expired={expired} onToken={(t) => { tokens.set(t); enter(); }} />;

  const signOut = isMock ? undefined : () => {
    tokens.clear();
    clearDrafts();
    setExpired(null);
    setAuthed(false);
    adapter.closeOwner().catch(() => {}); // the token is gone from here either way
  };
  return (
    <LiveProvider adapter={adapter}>
      <Shell route={route} mock={isMock} onSignOut={signOut}>
        {route.name === "overview" && <Overview />}
        {route.name === "runs" && <Runs />}
        {route.name === "kanban" && <BoardView key={route.project ?? "all"} scope={route.project ?? "all"} item={route.item} />}
        {route.name === "ultron" && <Persona />}
        {route.name === "project" && <ProjectDetail key={route.slug} slug={route.slug} />}
        {route.name === "not_found" && (
          <div className="ds">
            <div className="page-head"><h1>No such page</h1></div>
            <a className="link" href={href.overview}>Back to home</a>
          </div>
        )}
      </Shell>
    </LiveProvider>
  );
}
