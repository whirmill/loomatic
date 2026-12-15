# Third-party notices

The code and documentation of this repository are the owner's own work, except the
third-party material listed here. Each item keeps its upstream licence; that licence,
not the repository's, governs it. Notices of changes are given per item.

## Codex skills removed

The dormant Codex skill catalog is gone: no third-party Codex skill is vendored in
`codex/` or fetched at install time any more. Codex loads only the shared skills below
(`skills/`). The skills it formerly carried remain available from their upstream
projects; this table is their record (the repository history is not relied on for it).
"Vendored" skills (MIT or Apache-2.0) were kept in the repository with their upstream
licence text and a `.vendor-source.json` record; "fetched" skills (GPL-3.0, CC-BY-SA-4.0
or no declared licence) were never redistributed here, only downloaded at install time
and verified against a digest; "source-only" skills were listed but never installed, and
no upstream commit was recorded for them.

| Skill | Upstream | Path | Commit | Licence | How it was kept |
|---|---|---|---|---|---|
| `agents-sdk` | [cloudflare/skills](https://github.com/cloudflare/skills) | `skills/agents-sdk` | `e96fbc77bcedab03c5f00378103d6453ca8dafc0` | Apache-2.0 | vendored |
| `building-secure-contracts` | [trailofbits/skills](https://github.com/trailofbits/skills) | `plugins/building-secure-contracts/skills/audit-prep-assistant` | `650f6e370031ced31f924d4c1c453a64a4063709` | CC-BY-SA-4.0 | fetched |
| `burpsuite-project-parser` | [trailofbits/skills](https://github.com/trailofbits/skills) | `plugins/burpsuite-project-parser/skills/burpsuite-project-parser` | not recorded | CC-BY-SA-4.0 | source-only |
| `chatgpt-apps` | [openai/skills](https://github.com/openai/skills) | `skills/.curated/chatgpt-apps` | `14f4eb1410aca89371166bc7e7a567435f3ace05` | Apache-2.0 | vendored |
| `create-auth` | [better-auth/skills](https://github.com/better-auth/skills) | `better-auth/create-auth` | not recorded | none declared | source-only |
| `data-structure-protocol` | [k-kolomeitsev/data-structure-protocol](https://github.com/k-kolomeitsev/data-structure-protocol) | `skills/data-structure-protocol` | `2860ff46175e6c664adaa78c47cdcc4c5086227b` | Apache-2.0 | vendored |
| `evaluation` | [muratcankoylan/Agent-Skills-for-Context-Engineering](https://github.com/muratcankoylan/Agent-Skills-for-Context-Engineering) | `skills/evaluation` | `9cd30737856f44e23ee8f88ea27ab90149cb31df` | MIT | vendored |
| `fastapi-router-py` | [microsoft/skills](https://github.com/microsoft/skills) | `.github/plugins/azure-sdk-python/skills/fastapi-router-py` | `e1f9cce11758d305e6c77683fe34ccc394586291` | MIT | vendored |
| `graphql-operations` | [apollographql/skills](https://github.com/apollographql/skills) | `skills/graphql-operations` | `1e1ba0ec292206c6dd9ad15a8f50efece7a7e2aa` | MIT | vendored |
| `graphql-schema` | [apollographql/skills](https://github.com/apollographql/skills) | `skills/graphql-schema` | `1e1ba0ec292206c6dd9ad15a8f50efece7a7e2aa` | MIT | vendored |
| `insecure-defaults` | [trailofbits/skills](https://github.com/trailofbits/skills) | `plugins/insecure-defaults/skills/insecure-defaults` | `3fd5bababa4f2e9f66173e63910af146ef6b2755` | CC-BY-SA-4.0 | fetched |
| `jupyter-notebook` | [openai/skills](https://github.com/openai/skills) | `skills/.curated/jupyter-notebook` | `77963424cd7687fd52e5fcfdd3f08d826ab9b1ab` | Apache-2.0 | vendored |
| `memory-systems` | [muratcankoylan/Agent-Skills-for-Context-Engineering](https://github.com/muratcankoylan/Agent-Skills-for-Context-Engineering) | `skills/memory-systems` | `9cd30737856f44e23ee8f88ea27ab90149cb31df` | MIT | vendored |
| `microsoft--mcp-builder` | [microsoft/skills](https://github.com/microsoft/skills) | `.github/skills/mcp-builder` | `e1f9cce11758d305e6c77683fe34ccc394586291` | MIT | vendored |
| `mongodb-connection` | [mongodb/agent-skills](https://github.com/mongodb/agent-skills) | `skills/mongodb-connection` | `e93609d42c4a89264d6ebf2bb5a07e8d4392c19b` | Apache-2.0 | vendored |
| `mongodb-query-optimizer` | [mongodb/agent-skills](https://github.com/mongodb/agent-skills) | `skills/mongodb-query-optimizer` | `09e4b740a89c01a0f76333ac73fc9c858d935aa8` | Apache-2.0 | vendored |
| `mongodb-schema-design` | [mongodb/agent-skills](https://github.com/mongodb/agent-skills) | `skills/mongodb-schema-design` | `25c7ffa26a1873889ceb7cf375fdad63a50218a2` | Apache-2.0 | vendored |
| `mongodb-search-and-ai` | [mongodb/agent-skills](https://github.com/mongodb/agent-skills) | `skills/mongodb-search-and-ai` | `337d6e14bae2c7148be0158b8c34f19314f292ba` | Apache-2.0 | vendored |
| `multi-agent-patterns` | [muratcankoylan/Agent-Skills-for-Context-Engineering](https://github.com/muratcankoylan/Agent-Skills-for-Context-Engineering) | `skills/multi-agent-patterns` | `60d36c2f640cc26f6df3908f5bdbb58e72f3a654` | MIT | vendored |
| `next-best-practices` | [vercel-labs/next-skills](https://github.com/vercel-labs/next-skills) | `skills/next-best-practices` | `31e6ebd130eb63a0310d04c66f7e8d4f2bdd3196` | none declared | fetched |
| `next-cache-components` | [vercel-labs/next-skills](https://github.com/vercel-labs/next-skills) | `skills/next-cache-components` | `038954e07bfc313e97fa5f6ff7caf87226e4a782` | none declared | fetched |
| `next-upgrade` | [vercel-labs/next-skills](https://github.com/vercel-labs/next-skills) | `skills/next-upgrade` | `d428df588da726a7a54bf879962e8b911850ee44` | none declared | fetched |
| `performance` | [addyosmani/web-quality-skills](https://github.com/addyosmani/web-quality-skills) | `skills/performance` | `2c8612260b2120713faa238e9dfa4b8ce316e6b7` | MIT | vendored |
| `playwright` | [openai/skills](https://github.com/openai/skills) | `skills/.curated/playwright` | `a5119697b819090e00e5d11ee1d86834d7c1043a` | Apache-2.0 | vendored |
| `postgres` | [sanjay3290/ai-skills](https://github.com/sanjay3290/ai-skills) | `skills/postgres` | `eab16426999c9657fb496cb23314288a20757a7b` | Apache-2.0 | vendored |
| `postgres-best-practices` | [supabase/agent-skills](https://github.com/supabase/agent-skills) | `skills/supabase-postgres-best-practices` | `7a646f8812ec8d21cc8735d5b3fe67c9b5e665db` | MIT | vendored |
| `prompt-engineering` | [NeoLabHQ/context-engineering-kit](https://github.com/NeoLabHQ/context-engineering-kit) | `plugins/customaize-agent/skills/prompt-engineering` | `906c96801dd5b2e95b7fec9ddd419731d8345afd` | GPL-3.0 | fetched |
| `pydantic-models-py` | [microsoft/skills](https://github.com/microsoft/skills) | `.github/plugins/azure-sdk-python/skills/pydantic-models-py` | `e1f9cce11758d305e6c77683fe34ccc394586291` | MIT | vendored |
| `qdrant--skills` | [qdrant/skills](https://github.com/qdrant/skills) | `skills/qdrant-deployment-options` | `1fbd43d5748eb9da290ffd47c54350a8e8ac6832` | Apache-2.0 | vendored |
| `react-email` | [resend/resend-skills](https://github.com/resend/resend-skills) | `skills/react-email` | `f1f778b986e02e1d3a8660069ed3f01b63bedfef` | MIT | vendored |
| `react-flow-node-ts` | [microsoft/skills](https://github.com/microsoft/skills) | `.github/plugins/azure-sdk-typescript/skills/react-flow-node-ts` | `e1f9cce11758d305e6c77683fe34ccc394586291` | MIT | vendored |
| `rust-best-practices` | [apollographql/skills](https://github.com/apollographql/skills) | `skills/rust-best-practices` | `2075a99312818a9a775fc83bf3fbb29a475e716e` | MIT | vendored |
| `security-best-practices` | [openai/skills](https://github.com/openai/skills) | `skills/.curated/security-best-practices` | `5c8f1e26803bcfaffeceef1e7accbcf7e388417a` | Apache-2.0 | vendored |
| `security-ownership-map` | [openai/skills](https://github.com/openai/skills) | `skills/.curated/security-ownership-map` | `5c8f1e26803bcfaffeceef1e7accbcf7e388417a` | Apache-2.0 | vendored |
| `security-threat-model` | [openai/skills](https://github.com/openai/skills) | `skills/.curated/security-threat-model` | `5c8f1e26803bcfaffeceef1e7accbcf7e388417a` | Apache-2.0 | vendored |
| `semgrep-rule-creator` | [trailofbits/skills](https://github.com/trailofbits/skills) | `plugins/semgrep-rule-creator/skills/semgrep-rule-creator` | `8655937ac0552297f13ff3b3943e2844560e3e78` | CC-BY-SA-4.0 | fetched |
| `semgrep-rule-variant-creator` | [trailofbits/skills](https://github.com/trailofbits/skills) | `plugins/semgrep-rule-variant-creator/skills/semgrep-rule-variant-creator` | `e1427d920d6ea11d53ccdf93658dadd2e9df5f60` | CC-BY-SA-4.0 | fetched |
| `skill-optimizer` | [hqhq1025/skill-optimizer](https://github.com/hqhq1025/skill-optimizer) | `skills/skill-optimizer` | `f10e5d85371f72841459493ed750f45ed9afa99d` | MIT | vendored |
| `sql-queries` | [phuryn/pm-skills](https://github.com/phuryn/pm-skills) | `pm-data-analytics/skills/sql-queries` | `a372bee16dc2275e26078ca70a2eb7614ea316f7` | MIT | vendored |
| `static-analysis` | [trailofbits/skills](https://github.com/trailofbits/skills) | `plugins/static-analysis/skills/sarif-parsing` | `8f92c6dee05a130f7f7840806b1f3a8e58fb48df` | CC-BY-SA-4.0 | fetched |
| `terraform-search-import` | [hashicorp/agent-skills](https://github.com/hashicorp/agent-skills) | `terraform/code-generation/skills/terraform-search-import` | not recorded | MPL-2.0 | source-only |
| `terraform-skill` | [antonbabenko/terraform-skill](https://github.com/antonbabenko/terraform-skill) | `.` | `5a68694c647526d95859f972bea3a2ae4e9cdfa7` | Apache-2.0 | vendored |
| `terraform-stacks` | [hashicorp/agent-skills](https://github.com/hashicorp/agent-skills) | `terraform/module-generation/skills/terraform-stacks` | not recorded | MPL-2.0 | source-only |
| `terraform-test` | [hashicorp/agent-skills](https://github.com/hashicorp/agent-skills) | `terraform/code-generation/skills/terraform-test` | not recorded | MPL-2.0 | source-only |
| `tool-design` | [muratcankoylan/Agent-Skills-for-Context-Engineering](https://github.com/muratcankoylan/Agent-Skills-for-Context-Engineering) | `skills/tool-design` | `9cd30737856f44e23ee8f88ea27ab90149cb31df` | MIT | vendored |
| `zustand-store-ts` | [microsoft/skills](https://github.com/microsoft/skills) | `.github/plugins/azure-sdk-typescript/skills/zustand-store-ts` | `e1f9cce11758d305e6c77683fe34ccc394586291` | MIT | vendored |

## Shared skills

| Path | Upstream | Licence | Notice |
|---|---|---|---|
| `skills/frontend-design/SKILL.md` | [openai/skills](https://github.com/openai/skills) `skills/.curated/frontend-skill` (vendored by 2026-04-29 as `codex/.codex/skills/frontend-skill`, upstream tree digest `898ed8a02f5e`; rewritten), with the accessibility core of [addyosmani/web-quality-skills](https://github.com/addyosmani/web-quality-skills) `skills/accessibility` merged in | Apache-2.0 (`skills/frontend-design/LICENSE.txt`); the merged accessibility guidance is MIT (text in `skills/frontend-design/NOTICE`) | `skills/frontend-design/NOTICE` |
| `skills/frontend-design/references/WCAG.md` | [addyosmani/web-quality-skills](https://github.com/addyosmani/web-quality-skills) `skills/accessibility/references/WCAG.md` @ `3f0fd0791dc7` (reduced to a link index), Copyright (c) 2026 Addy Osmani | MIT (text in `skills/frontend-design/NOTICE`) | `skills/frontend-design/NOTICE` |
| `skills/modern-python/` | [trailofbits/skills](https://github.com/trailofbits/skills) `plugins/modern-python/skills/modern-python` @ `bb5c353abc39` (adapted), by Trail of Bits | CC-BY-SA-4.0; the adaptation is CC-BY-SA-4.0 too | `skills/modern-python/NOTICE` |

## Runtime dependencies

Packages installed at bootstrap from their registries (npm, PyPI, Homebrew, release
archives) are not vendored and keep their own licences. `pi/.pi/agent/packages/pi-render/NOTICE`
lists the npm packages pi-render loads and the MIT-licensed prior art it read.

## Owner-authored material

`tools/gpu/providers/colab/` (imported from a first-party kit, see `tools/gpu/providers/colab/PROVENANCE.md`)
and `tools/gpu/providers/vast/` are first-party work and carry no third-party notice.
