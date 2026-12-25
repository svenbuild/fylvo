# AGENTS.md

Rules for coding agents working on Fylvo, a self-hosted cloud storage.

- Parts: server in Go (`/`), web app in React (`frontend/`), desktop app in Tauri (`desktop/`), Android app in Kotlin (`android/`). See `CONTRIBUTING.md` for builds and tests.
- While iterating run only the affected tests (`go test ./<package>`, `node --test frontend/scripts/<name>.test.mjs`). `scripts/test.sh` once before pushing code.
- A push to `main` does not change the owner's server (NAS), and a merged app change is not in anyone's app before a release. Say this after every change.
- The app is for people who are not technical: it decides by itself instead of asking, and nothing that is visible today moves behind "More" or a submenu.
- Commits, branches, PRs and releases never mention AI tools or assistants, and have no co-author lines for them.
