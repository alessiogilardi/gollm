# Fase 0 · CI e rilasci (I1)

**Obiettivo di riferimento:** I1 in [obiettivi](../../obiettivi.md). **Stato:** approvato dall'utente ("vai con tutto"); le scelte marcate *[scelta di Claude]* sono da verificare in lettura.

## Perché

Le fasi 1–5 cambiano il percorso delle richieste. Serve una rete che fermi una modifica rotta prima che arrivi su `main`, e un modo per portare un binario sul Pi senza compilarlo a mano. Le convenzioni vengono dai progetti Python dell'utente (skill `py-project-creator`): stesso flusso di rilascio, stessi hook, stessi gitmoji.

## Obiettivi

- Ogni push e ogni pull request eseguono `make check` e `make dist`.
- Ogni push su `main` avvia il flusso di rilascio, come nei progetti Python. Si pubblica una versione solo se dall'ultimo tag c'è almeno un commit che la richiede (per esempio ✨ o 🐛); la versione deriva dai gitmoji.
- Il rilascio pubblica su GitHub i binari di `make dist` con un file `SHA256SUMS`, e un `CHANGELOG.md` generato dalla storia.
- Gli hook locali applicano le stesse regole della CI: formattazione, vet, test prima del push, gitmoji obbligatorio e nessun `Co-authored-by`.

## Non obiettivi

- Pubblicazione su registri di pacchetti o immagini container.
- Firma dei binari.
- Test sul Pi in CI.

## Anti-obiettivi

- Una nuova dipendenza nel modulo Go.
- Binari compilati da codice diverso da quello che ha passato la CI. Il commit di rilascio generato cambia solo `CHANGELOG.md`; i binari si compilano dal suo tag, che ha lo stesso codice Go del commit testato *[scelta di Claude]*.
- Versioni scritte a mano.

## Vincoli

- Le GitHub Action sono fissate per SHA, con la versione in commento, come nel template Python.
- Permessi minimi: `contents: read`, e `contents: write` solo nel job di rilascio.
- Le versioni delle action e di python-semantic-release sono quelle del template (`actions/checkout` v7.0.1, python-semantic-release v10.7.0). `actions/setup-go` non è nel template: il suo SHA si risolve al momento dell'implementazione con `gh api`.
- La versione nella riga `ready` deriva già da `git describe` nel `Makefile`: deve valere il tag del rilascio.

## Approcci considerati

1. **python-semantic-release con parser emoji (scelto).** È lo stesso flusso dei progetti Python dell'utente: la versione si calcola dai gitmoji, il changelog si genera dai template già scritti. Costo: uno strumento Python nella CI di un progetto Go, e la compilazione va fatta in uno step separato, perché l'immagine dell'action non ha Go.
2. **Tag manuali e GoReleaser.** È lo standard dei progetti Go e produce archivi e checksum senza script. Ma la versione va scelta a mano, e si aggiunge uno strumento che non serve altrove.
3. **Workflow minimale su tag manuale** (`make dist` e `gh release upload`). È il più semplice, ma senza changelog né versione automatica.

Scelto il primo perché la regola "il gitmoji decide la versione" vale già per tutti i progetti dell'utente.

## Decisioni

- **Configurazione di python-semantic-release** in `releaserc.toml` alla radice *[scelta di Claude: evita un `pyproject.toml` in un progetto Go]*. Se la versione fissata non legge `releaserc.toml`, il piano prevede il ripiego su un `pyproject.toml` con la sola sezione `[tool.semantic_release]`. Nessun `version_toml` e nessun `version_variables`: la versione vive solo nei tag `v*`.
- **Parser e livelli** identici al template: 💥 major (minor sotto 1.0.0), ✨ minor, 🐛 🚑️ 🩹 ⚡️ 🔒️ 📦 🔥 ⏪️ patch, il resto nulla. Il commit di rilascio è `🔧 Release v{version}`.
- **Tag di partenza.** Quasi tutta la storia usa lo stile `feat:`/`docs:`, che il parser emoji ignora; gli ultimi commit usano già 📝. All'inizio della fase, prima di creare il ramo, si crea il tag `v0.0.0` sull'ultimo commit di `main`, come fa lo script Python. I commit della fase 0 (👷, 🔧, 📝) non rilasciano nulla. Il primo rilascio reale, `v0.1.0`, arriva con il primo `✨` della fase 1. Per verificare il flusso prima, si può fare un commit ✨ di prova solo se l'utente lo chiede.
- **Workflow** come nel template: `ci.yml` (pull request, push sui rami diversi da `main`, `workflow_call`) e `release.yml` (push su `main`: chiama la CI, poi rilascia). Il job di rilascio:
  1. fissa il ramo sul commit testato con `git reset --hard ${{ github.sha }}`;
  2. esegue python-semantic-release, che crea commit, tag e release;
  3. se c'è un rilascio, estrae il tag, installa Go dalla versione in `go.mod`, esegue `make dist`, scrive `SHA256SUMS` e carica i file con `gh release upload`.
- **CI:** `actions/setup-go` con `go-version-file: go.mod`, poi `make check` e `make dist`.
- **Hook** con `prek` e `.pre-commit-config.yaml`, avviato con `uvx prek` senza toccare il modulo Go *[scelta di Claude]*:
  - pre-commit: spazi finali, fine file, YAML, `test -z "$(gofmt -l .)"` (`gofmt -l` da solo esce con 0 anche con file non formattati), `go vet ./...`;
  - pre-push: `make check`;
  - commit-msg: gitmoji (stessa espressione del template) e nessun `Co-authored-by`.
- **Dependabot** per `github-actions` (prefisso `🔧`) e `gomod` (prefisso `📦`).
- **Documentazione:**
  - `README.md` spiega hook, rilasci e download dei binari, in italiano.
  - `AGENTS.md` dice che un push su `main` può pubblicare una versione, che i tag e `CHANGELOG.md` sono del rilascio e che la prossima versione si legge con il comando `--noop` di python-semantic-release.

## Lasciato a chi implementa

- La forma esatta dello script di upload, purché fallisca se manca un file.
- Il testo delle sezioni del README.

## Accettazione

- Una pull request con un test rotto fallisce in CI.
- `semantic-release --noop version --print` in locale stampa la versione attesa.
- Il primo rilascio contiene un binario per ogni piattaforma di `make dist` e `SHA256SUMS`, e `gollmd` scaricato stampa nella riga `ready` la versione del tag.
- Un commit senza gitmoji o con `Co-authored-by` viene rifiutato dall'hook.
