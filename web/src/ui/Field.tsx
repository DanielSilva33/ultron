// Ported from harnaissance (MIT), web/src/ui/Field.tsx; changed: a labelled control and one text field (label,
// hint, error wired by id) in place of the form kit. Licence: web/THIRD_PARTY/harnaissance/LICENSE.
import { useId, type ComponentProps, type ReactNode } from "react";
import { Input } from "@/components/ui/input";
import "./Field.css";

/** A `<label>` over the control it wraps, then a hint. */
export function Field({ label, hint, children }: { label: ReactNode; hint?: ReactNode; children: ReactNode }) {
  return (
    <label className="field">
      <span className="field-label">{label}</span>
      {children}
      {hint && <span className="field-hint">{hint}</span>}
    </label>
  );
}

/** A label over its input, then a hint and an error the input points at. */
export function TextField({ label, hint, error, ...rest }: Omit<ComponentProps<"input">, "id"> & { label: ReactNode; hint?: ReactNode; error?: string | null }) {
  const id = useId();
  const described = [hint && `${id}-hint`, error && `${id}-error`].filter(Boolean).join(" ");
  return (
    <div className="field-text">
      <label htmlFor={id}>{label}</label>
      <Input id={id} aria-invalid={error ? true : undefined} aria-describedby={described || undefined} {...rest} />
      {hint && <span id={`${id}-hint`} className="field-hint">{hint}</span>}
      {error && <p id={`${id}-error`} className="field-error">{error}</p>}
    </div>
  );
}
