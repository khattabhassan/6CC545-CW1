# 6CC545 CW2 submission

| Path | Content |
|---|---|
| `VIVA-VIDEO.md` | link to the recorded viva video (demo and code walkthrough) |
| `source/` | the single Go module: CW1 foundation plus Weeks 6-10, with tests, docs and scripts |
| `Dockerfile`, `compose.yaml`, `compose.secure.yaml`, `.env.example`, `.dockerignore` | deployment (plaintext lab and secure final deployment) |
| `RUNBOOK.md` | build, test, run and evidence-reproduction steps |
| `repository.txt` | repository, final tag and exact commits |
| `ACCEPTANCE.md` | CW2-RT0 and CW2-AT1 to CW2-AT7 results with evidence paths |
| `evidence/` | weekly checkpoint evidence (`week06` ... `week10`) and the final run (`final/`) |
| `cw1-weeks/` | CW1 weeks 1-5, fixed: each `weekNN/` is a standalone module that builds, tests and runs, with `EVIDENCE.txt` |
| `cw2-weeks/` | CW2 weeks 6-10 in order: each `weekNN/` is the code at that weekly checkpoint tag; it builds, passes every test (also under `-race`) and runs, with `EVIDENCE.txt` |
| `report/` | the 2,000-word technical report (`.docx` and the Markdown source) |
| `source/docs/implementation-log.md` | implementation log and AI-assistance statement |
| `source/docs/threat-model.md` | assets, trust boundaries, trust matrix and residual risks |

`secrets/` is never included. Generate it with `cmd/devcert` (see `RUNBOOK.md`, section 4).
