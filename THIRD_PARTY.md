# Third-party code

Ultron is under the MIT licence in [`LICENSE`](LICENSE). These parts came from other projects and keep their own licence, whose text is beside them.

| Project | Licence | What was taken |
|---|---|---|
| [harnaissance](https://github.com/lucianodiisouza/harnaissance) | [MIT](web/THIRD_PARTY/harnaissance/LICENSE), of the two it offers | The web panel's design base (`web/src/ui/`, `web/src/components/ui/`, `web/src/index.css`, `web/src/lib/utils.ts`), the board (`web/src/board/`), the sidebar (`web/src/components/Sidebar.*`), Home (`web/src/views/Overview.*`) and the login page (`web/src/views/Login.tsx`). Each file that was ported says so in its first line, with what changed. |
| [shadcn/ui](https://github.com/shadcn-ui/ui) | [MIT](web/THIRD_PARTY/shadcn-ui/LICENSE) | The pattern that harnaissance's `web/src/components/ui/` starts from; it came with those files. |

## What a build ships

Dependencies are not copied into this repository. A built binary holds the Go modules of `go.mod`, and one built with `-tags ui` also holds the web panel, with a font and the code of these npm packages:

| Package | Licence | Its text |
|---|---|---|
| `@fontsource/ibm-plex-mono` | SIL Open Font License 1.1 | [IBM Plex Mono](web/THIRD_PARTY/ibm-plex-mono/LICENSE), copied here: the font files are in the binary as they are |
| `class-variance-authority` | Apache-2.0 | `web/node_modules/class-variance-authority/LICENSE` |
| `clsx` | MIT | `web/node_modules/clsx/license` |
| `react` | MIT | `web/node_modules/react/LICENSE` |
| `react-dom` | MIT | `web/node_modules/react-dom/LICENSE`, and `web/node_modules/scheduler/LICENSE` for the package it brings |
| `tailwind-merge` | MIT | `web/node_modules/tailwind-merge/LICENSE.md` |

The panel's style sheet also holds the base rules of `tailwindcss` (MIT, `web/node_modules/tailwindcss/LICENSE`). `npm ci` in `web/` puts those files there. The text of a Go module's licence is in its folder of the module cache (`go list -m -f '{{.Dir}}' all`). A binary does not carry these texts by itself yet: whoever passes one on adds them.
