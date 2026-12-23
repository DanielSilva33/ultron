// Ported from harnaissance (MIT), web/src/ui/Button.tsx; changed: no Actions row. Licence: web/THIRD_PARTY/harnaissance/LICENSE.
import type { MouseEventHandler } from "react";
import { Button, type ButtonProps } from "@/components/ui/button";

export { Button };
export type ButtonVariant = NonNullable<ButtonProps["variant"]>;

/** The × that closes a modal or a drawer. */
export function CloseButton({ onClick }: { onClick?: MouseEventHandler<HTMLButtonElement> }) {
  return (
    <Button variant="icon" onClick={onClick} aria-label="Close">
      ×
    </Button>
  );
}
