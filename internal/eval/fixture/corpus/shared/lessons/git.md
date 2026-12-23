# Git lessons

## Never use a bare stash in a shared worktree

The stash stack is shared by every worktree of the repository. Another session can pop your entry. Park work in a temporary commit instead.

## Keep the author line clean

Commits carry the operator as the only author. No attribution trailers, and no message that ends in a `Key: value` line, because git parses it as a trailer.
