// Ported from harnaissance (MIT), web/src/ui/cx.ts. Licence: web/THIRD_PARTY/harnaissance/LICENSE.
/** Joins class names, skipping the falsy ones. */
export const cx = (...names: (string | false | null | undefined)[]) => names.filter(Boolean).join(" ");
