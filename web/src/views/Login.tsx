// Ported from harnaissance (MIT), web/src/Login.tsx; changed: one agent token in place of accounts.
// Licence: web/THIRD_PARTY/harnaissance/LICENSE.
import { useState, type FormEvent } from "react";
import { validToken, type TokenKind } from "../api/token";
import { NotYours } from "../board/Command";
import { Button, TextField } from "../ui";
import "./Login.css";

/** `expired`: what the brain refused, when this page could read before. */
export function Login({ onToken, expired }: { onToken: (t: string) => void; expired: TokenKind | null }) {
  const [value, setValue] = useState("");
  const [err, setErr] = useState<string | null>(null);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!validToken(value)) {
      setErr("Paste the agent token: 16 to 512 printable characters, no spaces.");
      return;
    }
    onToken(value.trim());
  };
  return (
    <main id="main-content" className="ds login">
      <form className="login-form" onSubmit={submit} noValidate>
        <h1>Sign in to Ultron</h1>
        {expired && <p className="login-expired" role="alert">{expired === "agent" ? "Token rejected or expired. Paste a fresh one." : "This browser is no longer yours to Ultron. Open the board again."}</p>}
        <TextField label="Agent token" hint="Kept in this tab only, and sent only to this address." error={err} type="password" autoComplete="off" spellCheck={false}
          value={value} onChange={(e) => { setValue(e.target.value); setErr(null); }} />
        <Button type="submit" variant="primary">Sign in</Button>
        <NotYours to="To need no token, and to answer from here" />
      </form>
    </main>
  );
}
