import type { ReactNode } from "react";
import type { Route } from "../lib/router";
import { Sidebar } from "./Sidebar";

export function Shell({ route, mock, onSignOut, children }: { route: Route; mock: boolean; onSignOut?: () => void; children: ReactNode }) {
  return (
    <div className="app">
      <a className="skip-link" href="#main-content" onClick={(e) => { e.preventDefault(); document.getElementById("main-content")?.focus(); }}>Skip to content</a>
      <Sidebar route={route} mock={mock} onSignOut={onSignOut} />
      <main id="main-content" tabIndex={-1} className="main">{children}</main>
    </div>
  );
}
