import { Component, type ErrorInfo, type ReactNode } from "react";
import { Button } from "../ui";

interface State {
  error: Error | null;
}

/** Last line of defence: a render fault shows a reload panel, not a blank page. */
export class ErrorBoundary extends Component<{ children: ReactNode }, State> {
  state: State = { error: null };

  static getDerivedStateFromError(error: unknown): State {
    return { error: error instanceof Error ? error : new Error(String(error)) };
  }

  componentDidCatch(error: unknown, info: ErrorInfo) {
    console.error("ultron: render fault", error, info.componentStack);
  }

  render() {
    if (!this.state.error) return this.props.children;
    return (
      <main className="ds" role="alert">
        <div className="page-head"><h1>This page broke</h1></div>
        <p className="muted">{this.state.error.message}</p>
        <Button onClick={() => location.reload()}>Reload</Button>
      </main>
    );
  }
}
