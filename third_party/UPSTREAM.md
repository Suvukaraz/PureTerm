# Vendored module provenance and update procedure

PureTerm's root `go.mod` replaces two external modules with local copies. The
following upstream **release reference commits** were resolved from their
public GitHub tags. They identify the declared upstream versions, not a
verified byte-for-byte reconstruction of the original vendoring operation.

| Local module | Declared release | Upstream release commit |
| --- | --- | --- |
| `third_party/gio` | Gio v0.10.3 | [`6cc1cf3ea6cbf63fc4a9d6abc45edd4a25930b91`](https://github.com/gioui/gio/commit/6cc1cf3ea6cbf63fc4a9d6abc45edd4a25930b91) |
| `third_party/gvcode` | gvcode v0.8.2 | [`95eef73f31e1704964d063a261b986f61d8695a2`](https://github.com/oligo/gvcode/commit/95eef73f31e1704964d063a261b986f61d8695a2) |

## Local changes

- Gio: see [`gio/PURETERM.md`](gio/PURETERM.md) for the existing file-by-file
  patch inventory (drag/drop, application IDs, icons, activation, font parsing).
- gvcode: inspection of the local editor and its PureTerm integration shows
  custom gutter/background styling, whitespace rendering, wrap markers,
  hidden-line/folding integration and editor APIs used by PureEdit. Treat
  these as areas to audit, not an exhaustive upstream diff.
- Both trees have their own LICENSE files; preserve them when updating.

## Before upgrading either module

1. Check out the release commit listed above in a separate upstream checkout.
   Compare the local subtree against it (`git diff --no-index` is useful).
2. Record the full local delta in an inventory or patch series; separate
   generated files, removed tests, and local API changes from upstream files.
3. Rebase local changes onto the chosen new upstream release, keeping their
   regression tests. Submit broadly useful, independent changes upstream
   where possible.
4. Test both Linux and Windows, with both terminal engines where supported.
   Verify drag-and-drop, activation, font fallback, editing, folding, syntax
   highlighting, wrapping, selection and clipboard operations.
5. Update root `go.mod`, this reference table, and module-specific notes in
   the same review. Never replace a vendored directory blindly.

`govulncheck` can help find known Go module vulnerabilities, but local
`replace` directives and native libraries require independent review of
upstream advisories and the actual vendored code.
