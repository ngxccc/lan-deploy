# Domain Docs Standard

- **Layout:** single-context (repo root)
- **Glossary:** `GLOSSARY.md` (ubiquitous language for PXE, TFTP, multicast, capture/restore, postinstall, WinAgent)
- **ADRs:** `docs/adr/` (numbered `NNNN-kebab-title.md`, currently `0001-keep-internal-server-flat.md`)
- **Supporting docs:** `docs/{bootassets,images,plugins-terabyte,postinstall}.md`

## Consumer Rules

| When | Must do |
|---|---|
| Introducing or renaming a domain concept, state enum, or wire term | Read `GLOSSARY.md` first; update it in the same PR |
| Changing package layout, transport protocol, or persistent format | Read relevant ADRs in `docs/adr/`; add a new ADR if decision is non-trivial / hard to reverse |
| Modifying `internal/server/` structure | Obey `docs/adr/0001-keep-internal-server-flat.md` (flat package; only `internal/server/webui` subdirectory allowed) |
| Specifying tickets or PRs | Use exact glossary terms; do not invent synonyms for existing concepts |

## ADR Format

Keep ADRs terse: Context → Decision → Consequences (include rollback cost / rejected alternatives). Never rewrite accepted ADRs silently; supersede with a new numbered ADR.
