# Fase 0 · CI e rilasci: piano di implementazione

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** CI su ogni push e pull request, rilascio automatico dai gitmoji con i binari di `make dist`, e hook locali con le stesse regole.

**Architecture:**
- `ci.yml` esegue `make check` e `make dist` ed è riusabile.
- `release.yml`, su `main`, chiama la CI, poi python-semantic-release crea commit di rilascio, tag e release; uno step successivo compila e carica i binari.
- Gli hook usano `prek` con `.pre-commit-config.yaml`.

**Tech Stack:**
- GitHub Actions: `actions/checkout`, `actions/setup-go`, `python-semantic-release`;
- `prek` (via `uvx`);
- Go 1.27.5;
- GNU Make.

**Spec:** `docs/superpowers/specs/2026-12-21-fase0-ci-rilasci-design.md`

## Global Constraints

- Nessuna modifica a `go.mod` o `go.sum`.
- Action fissate per SHA con la versione in commento:
  - `actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1`
  - `python-semantic-release/python-semantic-release@b700dbeb1f431a0fcc30a79f3f0869407fe07278 # v10.7.0`
  - `actions/setup-go`: SHA dell'ultima versione stabile. `gh` non è installato in locale: individua il tag con `git ls-remote --tags --sort=-v:refname https://github.com/actions/setup-go 'v*' | head -5` e usa lo SHA del commit (la riga `^{}`, se il tag è annotato).
- Permessi: `contents: read` a livello di workflow, `contents: write` solo nel job `release`.
- Commit di rilascio: `🔧 Release v{version}`; formato dei tag: `v{version}`.
- Livelli: 💥 major (minor sotto 1.0.0), ✨ minor, 🐛 🚑️ 🩹 ⚡️ 🔒️ 📦 🔥 ⏪️ patch, il resto nulla.
- Commit su un ramo `fase-0-ci`, merge in `main` con `git merge --no-ff` e messaggio gitmoji. Nessun `Co-authored-by`. Nessun push senza richiesta dell'utente.
- Revisione con `codex exec review --base main` prima del merge (vedi `CLAUDE.md`).

## Review Focus

- **Il tag `v0.0.0` manca o è su un commit sbagliato:** python-semantic-release calcolerebbe la versione da tutta la storia. Il tag è annotato, perché `git push --follow-tags` porta solo i tag annotati. Il task 5 verifica che sia sul remoto dopo il push.
- **`make dist` sul runner senza tag raggiungibile:** `git describe` restituirebbe un hash. Il checkout del job di rilascio usa `fetch-depth: 0` e il tag appena creato. Il task 3 verifica la riga `ready` del binario scaricato.
- **Un commit di merge di GitHub (`Merge pull request #N`):** l'hook gitmoji lo accetta già (`Merge `), il parser lo ignora. Nessun test: l'espressione è copiata dal template.
- **Il rilascio parte due volte per push ravvicinati:** il gruppo `concurrency` senza annullamento serializza. Copiato dal template.
- **`gh release upload` su una release creata da un altro job:** usa `GITHUB_TOKEN` con `contents: write` nello stesso job. Il task 3 lo verifica sul primo rilascio reale.

---

### Task 1: CI riusabile

**Files:**
- Create: `.github/workflows/ci.yml`
- Create: `.github/dependabot.yml`

**Interfaces:**
- Produces: il workflow `./.github/workflows/ci.yml` richiamabile con `workflow_call`, usato dal task 3.

- [ ] **Step 1: Crea il ramo**

Run: `git switch -c fase-0-ci`

- [ ] **Step 2: Scrivi `ci.yml`**

Trigger identici al template Python: `pull_request`, `push` con `branches-ignore: [main]`, `workflow_call`. Un job `check` su `ubuntu-latest` con questi step:
1. checkout;
2. `actions/setup-go` con `go-version-file: go.mod`;
3. `make check`;
4. `make dist`.

- [ ] **Step 3: Scrivi `dependabot.yml`**

Due ecosistemi mensili: `github-actions` con prefisso `"🔧"` e `gomod` con prefisso `"📦"`. Commento in testa come nel template.

- [ ] **Step 4: Verifica la sintassi**

Run: `uvx --from check-jsonschema check-jsonschema --builtin-schema vendor.github-workflows .github/workflows/ci.yml && uvx --from check-jsonschema check-jsonschema --builtin-schema vendor.dependabot .github/dependabot.yml`
Expected: `ok -- validation done` due volte.

- [ ] **Step 5: Commit**

```bash
git add .github/workflows/ci.yml .github/dependabot.yml
git commit -m "👷 Add the CI workflow and Dependabot"
```

Se l'hook gitmoji del task 2 non accetta 👷, usa `🔧`. Gli hook non sono ancora installati, quindi qui non succede.

### Task 2: Hook locali

**Files:**
- Create: `.pre-commit-config.yaml`
- Modify: `Makefile` (target `hooks`)

**Interfaces:**
- Produces: `make hooks`, che installa gli hook. È documentato nel task 4.

- [ ] **Step 1: Scrivi `.pre-commit-config.yaml`**

- `default_install_hook_types: [pre-commit, commit-msg, pre-push]`.
- Repo `pre-commit/pre-commit-hooks` `v6.0.0`: `trailing-whitespace`, `end-of-file-fixer`, `check-yaml`.
- Hook locali `language: system`, `pass_filenames: false`, `always_run: true`:
  - `gofmt`: `bash -c 'test -z "$(gofmt -l .)"'`;
  - `go vet`: `go vet ./...`;
  - `make check`, nello stage `pre-push`.
- `no-coauthored-by` e `gitmoji` copiati dal template (`~/.claude-personal/skills/py-project-creator/templates/pre-commit-config.yaml`), con 👷 aggiunto all'espressione dopo `🔧`.

- [ ] **Step 2: Aggiungi il target `hooks` al `Makefile`**

```make
hooks:
	uvx prek install
```

Aggiungi `hooks` a `.PHONY`.

- [ ] **Step 3: Installa ed esegui gli hook**

Run: `make hooks && uvx prek run --all-files --stage pre-push`
Expected: tutti gli hook `Passed`. Se `end-of-file-fixer` o `trailing-whitespace` modificano file, includi quelle correzioni nel commit dello step 5.

- [ ] **Step 4: Verifica il rifiuto dei messaggi**

Run: `git commit --allow-empty -m "add something"; echo $?`
Expected: hook `gitmoji` Failed, uscita diversa da 0.

Run: `git commit --allow-empty -m "$(printf '🔧 Test\n\nCo-authored-by: x <x@y>')"; echo $?`
Expected: hook `no-coauthored-by` Failed, uscita diversa da 0.

- [ ] **Step 5: Commit**

```bash
git add .pre-commit-config.yaml Makefile
git commit -m "🔧 Add git hooks for formatting, tests and commit messages"
```

### Task 3: Rilascio automatico

**Files:**
- Create: `releaserc.toml`
- Create: `templates/CHANGELOG.md.j2`, `templates/.release_notes.md.j2`, `templates/.sections.md.j2`
- Create: `.github/workflows/release.yml`

**Interfaces:**
- Consumes: `ci.yml` (task 1).
- Produces: tag `v*`, `CHANGELOG.md` e release GitHub con `gollmd-*` e `SHA256SUMS`.

- [ ] **Step 1: Scrivi `releaserc.toml`**

Copia le sezioni `[tool.semantic_release*]` del template `pyproject.toml`, rinominate `[semantic_release*]`, con queste differenze:
- nessun `version_toml`;
- nessun `build_command`;
- nessuna sezione `publish`.

Il resto resta uguale: `tag_format`, `commit_parser = "emoji"`, `commit_message`, `allow_zero_version`, `major_on_zero`, `branches.main`, opzioni del parser con 👷 aggiunto a `other_allowed_tags` e `allowed_tags`, e `changelog` con `mode = "init"` e `template_dir = "templates"`.

- [ ] **Step 2: Copia i template del changelog**

Copia i tre file da `~/.claude-personal/skills/py-project-creator/templates/changelog/` in `templates/`, senza modifiche.

- [ ] **Step 3: Crea il tag di partenza e verifica la versione calcolata**

Run: `git tag -a v0.0.0 -m "Release baseline" main && uvx --from python-semantic-release==10.7.0 semantic-release -c releaserc.toml --noop version --print`
Expected: il comando legge la config senza errori di formato. Sul ramo `fase-0-ci`, che non è un ramo di rilascio, può segnalare che il ramo non è configurato o che non c'è nulla da rilasciare: entrambi gli esiti vanno bene. La verifica della versione si ripete su `main` nel task 5. Il tag `v0.0.0` resta locale fino al push.


- [ ] **Step 4: Scrivi `release.yml`**

Struttura copiata dal template Python, con queste differenze:
- lo step `Release` passa `config_file: releaserc.toml`: l'action v10.7.0 ha l'input `config_file`, mentre per default leggerebbe `pyproject.toml`;
- al posto di `publish-action`, tre step con `if: steps.release.outputs.released == 'true'`:
  1. `git checkout ${{ steps.release.outputs.tag }}`;
  2. `actions/setup-go` con `go-version-file: go.mod`;
  3. lo script di upload:

```bash
set -euo pipefail
make dist
files="gollmd-linux-armv7 gollmd-linux-arm64 gollmd-linux-amd64 gollmd-darwin-arm64 gollmd-windows-amd64.exe"
for f in $files; do test -f "dist/$f" || { echo "missing dist/$f"; exit 1; }; done
(cd dist && sha256sum $files > SHA256SUMS)
(cd dist && gh release upload "${{ steps.release.outputs.tag }}" $files SHA256SUMS)
```

  L'elenco dei file deve coincidere con il target `dist` del `Makefile`. Se cambia uno dei due, cambia anche l'altro.

  con `env: GH_TOKEN: ${{ secrets.GITHUB_TOKEN }}`.

- [ ] **Step 5: Verifica la sintassi**

Run: `uvx --from check-jsonschema check-jsonschema --builtin-schema vendor.github-workflows .github/workflows/release.yml`
Expected: `ok -- validation done`.

- [ ] **Step 6: Commit**

```bash
git add releaserc.toml templates .github/workflows/release.yml
git commit -m "👷 Release from gitmoji commits with python-semantic-release"
```

### Task 4: Documentazione

**Files:**
- Modify: `README.md` (sezione "Sviluppo", nuova sottosezione "Rilasci")
- Modify: `AGENTS.md` (sezione "Working here")

- [ ] **Step 1: README**

In italiano, nello stile del README:
- `make hooks` per installare gli hook;
- che cosa controllano gli hook;
- un push su `main` è un rilascio, e la tabella emoji → livello;
- dove scaricare i binari e come verificarli con `sha256sum -c SHA256SUMS`;
- il comando `--noop` per vedere la prossima versione.

- [ ] **Step 2: AGENTS.md**

Aggiungi a "Working here":

```markdown
- A push to `main` runs the release: the gitmoji of each commit since the last tag decides whether a version comes out, and which one
  (`releaserc.toml`). Tags `v*` and `CHANGELOG.md` belong to the release: leave them to it. Before
  the user pushes `main`, tell them the version
  `uvx --from python-semantic-release==10.7.0 semantic-release -c releaserc.toml --noop version --print`
  prints (it may print that nothing will be released).
```

Correggi anche la riga sulla lingua dei commit: i messaggi iniziano con un gitmoji.

- [ ] **Step 3: Verifica e commit**

Run: `make check`
Expected: PASS.

```bash
git add README.md AGENTS.md
git commit -m "📝 Document hooks and releases"
```

### Task 5: Revisione e merge

- [ ] **Step 1: Revisione Codex**

Run: `codex exec review --base main`
Correggi i rilievi fondati, con un commit ciascuno, e ripeti la revisione se cambia il comportamento. Riporta all'utente i rilievi corretti e quelli respinti con il motivo.

- [ ] **Step 2: Merge**

```bash
git switch main
git merge --no-ff fase-0-ci -m "🔀 Merge CI and releases"
```

- [ ] **Step 3: Chiedi all'utente il push**

Su `main` esegui il comando `--noop` del task 3: deve indicare che non c'è nulla da rilasciare, perché i commit della fase usano 👷, 🔧 e 📝. Mostra il risultato all'utente. Il push di `main` con `--follow-tags`, che porta anche `v0.0.0`, lo autorizza l'utente. Dopo il push:

- verifica il tag sul remoto con `git ls-remote --tags origin v0.0.0`;
- se l'utente lo autorizza, apri una pull request di prova da un ramo con un test rotto (per esempio un `t.Fatal` in un test esistente), verifica che la CI fallisca, poi chiudi la pull request e cancella il ramo, locale e remoto. È l'unica verifica negativa della CI, e la richiede la spec. Il primo rilascio reale, `v0.1.0`, arriva con il primo ✨ della fase 1. Quando esce, verifica:
- i file `gollmd-*` e `SHA256SUMS`;
- la riga `ready` di un binario scaricato, che deve riportare la versione del tag.
