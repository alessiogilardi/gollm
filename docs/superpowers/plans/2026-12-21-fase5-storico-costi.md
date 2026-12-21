# Fase 5 · Storico e costi: piano di implementazione

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Snapshot dei contatori, eventi JSONL e costo stimato. Tutto spento di default e isolato dal percorso di inoltro.

**Architecture:**
- Un nuovo pacchetto `internal/storage` contiene lo snapshot (lettura e scrittura atomica) e il writer degli eventi (coda limitata, goroutine, rotazione).
- `metrics` espone esportazione e ripristino dei contatori.
- Il calcolo dei costi vive in `metrics`, con le tariffe passate dalla config.
- `cmd/gollmd` coordina avvio, intervallo e chiusura.

**Tech Stack:** Go 1.27.5, libreria standard (`os`, `encoding/json`, `path/filepath`).

**Spec:** `docs/superpowers/specs/2026-12-21-fase5-storico-costi-design.md` (prerequisito: fasi 1–4 completate). I tre task funzionali sono indipendenti e si possono consegnare in quest'ordine, anche in momenti diversi.

## Global Constraints

| Campo | Default | Vincolo |
|---|---|---|
| `storage.snapshot_path` | vuoto | |
| `storage.snapshot_interval` | `10m` | minimo `1m` |
| `storage.events_path` | vuoto | |
| `storage.events_max_bytes` | `10485760` | |
| `storage.events_keep` | `3` | |
| `storage.events_queue` | `1024` | |

- Formato dello snapshot: `{"version":1,…}`; una versione sconosciuta o un file corrotto vengono rinominati `.bad`.
- Chiusura: dopo lo spegnimento HTTP esistente (30 s), al massimo 3 s in tutto, con due scadenze separate. Prima 2 s per chiudere il writer degli eventi, poi 1 s, con un contesto nuovo, per l'ultimo snapshot, che include gli eventi persi alla chiusura. Un writer bloccato non toglie tempo allo snapshot.
- Metriche: `gollm_events_dropped_total` e `gollm_storage_errors_total{kind}`, con `kind` fra `snapshot` ed `events`. Al massimo un avviso al minuto per tipo.
- Tariffe: `prices.currency`, `prices.unit_tokens`, `prices.models["provider/modello"] = {prompt, completion}`. Si usano solo i token `reported`. Costi passati mai ricalcolati.
- Con `storage` e `prices` assenti nessun file viene creato e nulla cambia.
- Ramo `fase-5-storico`, commit gitmoji, merge `--no-ff`, revisione `codex exec review --base main`.

## Review Focus

- **La directory dello snapshot non esiste o non è scrivibile:** il gateway parte, segnala l'errore e conta `storage_errors`. Coperto da `TestSnapshotDirMissing` (task 2).
- **Un salvataggio bloccato alla chiusura:** il processo esce comunque entro il limite. Il secondo `SIGTERM` resta gestito dal `signal.Reset` esistente, che il piano non tocca. Coperto da `TestFlushWithinDeadline` (task 2).
- **Un reload che cambia `snapshot_path` o `events_path`:** i percorsi vecchi restano in uso e un log lo segnala. Coperto da `TestStoragePathNotReloaded` (task 2, esteso a `events_path` nel task 3).
- **Rotazione con `events_keep: 0`:** il file corrente viene troncato senza conservare copie. Coperto da un caso di `TestRotation` (task 3).
- **Un modello passthrough senza tariffa:** il costo è `partial` e la richiesta è contata fra le escluse, mai a costo zero. Coperto da `TestCostWithoutPrice` (task 4).

---

### Task 1: Configurazione e servizio systemd

**Files:**
- Modify: `internal/config/config.go` (`Storage`, `Prices`, `validate`), `deploy/gollmd.service`
- Test: `internal/config/config_test.go`

**Interfaces:**
- Produces:

```go
type Storage struct {
	SnapshotPath     string        `yaml:"snapshot_path"`
	SnapshotInterval time.Duration `yaml:"snapshot_interval"`
	EventsPath       string        `yaml:"events_path"`
	EventsMaxBytes   int64         `yaml:"events_max_bytes"`
	EventsKeep       int           `yaml:"events_keep"`
	EventsQueue      int           `yaml:"events_queue"`
}
type Price struct{ Prompt, Completion float64 } // yaml:"prompt","completion"
type Prices struct {
	Currency   string           `yaml:"currency"`
	UnitTokens int64            `yaml:"unit_tokens"`
	Models     map[string]Price `yaml:"models"`
}
// Config gains Storage Storage `yaml:"storage"` and Prices *Prices `yaml:"prices"`
```

- [ ] **Step 1: Crea il ramo e scrivi i test**

Run: `git switch -c fase-5-storico`

- Default della tabella dei vincoli.
- Sono errori:
  - `snapshot_interval: 30s`;
  - `events_max_bytes: 0`;
  - `events_keep: -1`;
  - `events_queue: 0`;
  - `prices` senza `currency` o con `unit_tokens <= 0`;
  - una tariffa negativa;
  - una chiave di `models` senza `/`.

- [ ] **Step 2: Verifica che falliscano, implementa, verifica**

Run: `go test ./internal/config` → FAIL. Implementa, poi lo stesso comando → PASS.

- [ ] **Step 3: Servizio systemd**

Aggiungi `StateDirectory=gollmd` a `deploy/gollmd.service`, con un commento: snapshot ed eventi vanno in `/var/lib/gollmd/`.

- [ ] **Step 4: Commit**

```bash
git add internal/config deploy/gollmd.service
git commit -m "✨ Add storage and prices to the configuration"
```

### Task 2: Snapshot dei contatori

**Files:**
- Create: `internal/storage/snapshot.go`, `internal/storage/snapshot_test.go`
- Modify: `internal/metrics/metrics.go` (`Export`, `Restore`, `since`), `cmd/gollmd/main.go`, `internal/server/server.go` (accesso al registro)
- Test: `cmd/gollmd/main_test.go`

**Interfaces:**
- Produces:

```go
// package metrics
type Counters struct { /* versioned, JSON: targets, service totals, per-alias/client counters, costs */ }
func (r *Registry) Export(now time.Time) Counters
func (r *Registry) Restore(c Counters) // sets totals; does not touch inflight, cooldowns, latency samples
// package storage
func SaveSnapshot(ctx context.Context, path string, c metrics.Counters) error // temp file + rename; returns ctx.Err() if ctx ends first
func flushWithin(ctx context.Context, f func()) bool // package main: runs f in a goroutine, false if ctx ends first
func LoadSnapshot(path string) (metrics.Counters, bool, error)   // ok=false if absent
```

- `/stats` aggiunge `since` (`json:"since"`).

- [ ] **Step 1: Scrivi i test**

**`storage`:**
- `TestSnapshotRoundTrip`: salvare e caricare dà gli stessi contatori.
- `TestSnapshotAtomic`: dopo un salvataggio non resta nessun file temporaneo nella directory.
- `TestSnapshotCorrupt`: un file non JSON, o con `version: 2`, dà un errore, e il chiamante lo rinomina `.bad`.
- `TestSnapshotDirMissing`: salvare in una directory inesistente restituisce un errore senza panic.
- `TestSaveHonoursContext`: con un contesto già scaduto `SaveSnapshot` restituisce `context.DeadlineExceeded`.

**`metrics`:**
- `TestRestoreDoesNotDuplicate`: `Restore(Export(t0))` seguito da `Export(t1)` dà gli stessi totali.
- `TestRestoreKeepsLiveState`: dopo `Restore`, `Service.Inflight` resta quello corrente.

**`main`:**
- `TestSnapshotLifecycle`:
  - avvia con `snapshot_path` in una `t.TempDir()`, fai 3 richieste e invia `SIGTERM`: il file esiste con i 3 conteggi;
  - al riavvio `/stats` mostra 3 richieste e `since` uguale al primo avvio;
  - senza `storage` la directory resta vuota.
- `TestFlushWithinDeadline` (unit test in `package main`): `flushWithin` con un contesto di 50 ms e una funzione bloccata restituisce falso entro 100 ms.
- `TestSnapshotDirMissingKeepsServing`: con `snapshot_path` in una directory inesistente il gateway parte, serve una richiesta, alla chiusura scrive su stderr un avviso che contiene `snapshot` ed esce con 0.
- `TestStoragePathNotReloaded`: un reload con un altro `snapshot_path` lascia il percorso vecchio e scrive un avviso su stderr.

- [ ] **Step 2: Verifica che falliscano**

Run: `go test ./internal/storage ./internal/metrics ./cmd/gollmd`
Expected: FAIL.

- [ ] **Step 3: Implementa**

- **`main`:**
  - all'avvio carica lo snapshot, se configurato, e chiama `Restore`;
  - un ticker salva ogni `snapshot_interval` in una goroutine;
  - alla chiusura, dopo `httpServer.Shutdown`, chiude il writer degli eventi (task 3) con un contesto di 2 s, poi salva l'ultimo snapshot con un contesto nuovo di 1 s, entrambi tramite `flushWithin`;
  - `TestFlushWithinDeadline` copre anche la sequenza: con un writer bloccato, lo snapshot parte comunque con il suo secondo intero.
- **Errori:** ogni errore di scrittura incrementa `gollm_storage_errors_total{kind="snapshot"}` e passa per un limitatore di avvisi (uno al minuto per tipo).

- [ ] **Step 4: Verifica e commit**

Run: `go test -race ./...`
Expected: PASS.

```bash
git add internal cmd
git commit -m "✨ Save and restore counter snapshots with atomic writes"
```

### Task 3: Eventi JSONL

**Files:**
- Create: `internal/storage/events.go`, `internal/storage/events_test.go`
- Modify: `internal/server/server.go` (in `track`, dopo `Finish`), `cmd/gollmd/main.go`, `internal/metrics/metrics.go` (contatori `dropped`)

**Interfaces:**
- Produces:

```go
type EventWriter struct{ /* bounded channel, goroutine, rotation */ }
func NewEventWriter(path string, maxBytes int64, keep, queue int, onError func(error)) (*EventWriter, error)
// test seam in package storage: same writer over an injected file opener
func newEventWriter(open func() (io.WriteCloser, error), size func() int64, rotate func() error, queue int, onError func(error)) *EventWriter
func (w *EventWriter) Write(req metrics.Request) bool // false = dropped, never blocks
func (w *EventWriter) Dropped() int64                 // queue overflow + write failures
func (w *EventWriter) Close(ctx context.Context) (dropped int64)

// package server
type EventSink interface{ Write(metrics.Request) bool }
func (s *Server) SetEventSink(sink EventSink)
```

- [ ] **Step 1: Scrivi i test**

- `TestEventsOneLinePerRequest`: 3 `Write` danno 3 righe JSON con `id`, `alias`, `client`, `outcome`, `status`, `duration_ms`, `first_byte_ms`, `attempts`, token e `usage_partial`. Nessun prompt.
- `TestRotation`:
  - con `maxBytes` piccolo e `keep: 2`, dopo molte scritture esistono `events.jsonl`, `.1` e `.2`, e nessun `.3`;
  - con `keep: 0` esiste solo `events.jsonl`.
- `TestQueueFullDrops` (storage, con `newEventWriter` e un `io.WriteCloser` che blocca): `Write` restituisce falso oltre la coda senza bloccarsi (1000 chiamate in meno di 50 ms) e `Dropped()` aumenta.
- `TestWriteFailureCounted` (storage): con un `io.WriteCloser` che restituisce errore, l'evento è contato in `Dropped()` e `onError` riceve l'errore.
- `TestDroppedExposed` (server): con un `EventSink` finto, `/stats` ha `events_dropped` e `/metrics` ha `gollm_events_dropped_total` e `gollm_storage_errors_total{kind="events"}`. Il valore arriva da `EventWriter.Dropped()` tramite una funzione registrata nel `Registry`.
- `TestSinkCalledAfterFinish` (server): ogni richiesta conclusa arriva al sink una volta, con l'esito già impostato.
- `TestCloseHonoursDeadline`: `Close` con un contesto di 50 ms su un writer bloccato ritorna entro 100 ms e riporta gli eventi persi.

- [ ] **Step 2: Verifica che falliscano**

Run: `go test ./internal/storage ./internal/server`
Expected: FAIL.

- [ ] **Step 3: Implementa**

- La goroutine scrive con un `bufio.Writer` e fa flush a ogni evento.
- Prima di superare `maxBytes` ruota: chiude il file, rinomina `.N-1` in `.N` a scalare, poi il corrente in `.1`, e riapre.
- `onError` incrementa `gollm_storage_errors_total{kind="events"}` e passa per lo stesso limitatore di avvisi dello snapshot.
- `main` crea il writer solo con `events_path` impostato e lo chiude nella sequenza di chiusura, prima dello snapshot ed entro gli stessi 3 s.
- Estendi `TestStoragePathNotReloaded` a `events_path`.

- [ ] **Step 4: Verifica e commit**

Run: `go test -race ./...`
Expected: PASS.

```bash
git add internal cmd
git commit -m "✨ Write one JSONL event per request with a bounded queue and rotation"
```

### Task 4: Costo stimato

**Files:**
- Create: `internal/metrics/cost.go`, `internal/metrics/cost_test.go`
- Modify: `internal/metrics/request.go` (campi di costo), `internal/proxy/proxy.go` (tariffa applicata al tentativo), `internal/server/server.go` (`stats`), `internal/server/web/index.html`

**Interfaces:**
- Produces:

```go
type Cost struct {
	Currency string  `json:"currency"`
	Amount   float64 `json:"amount"`
	Partial  bool    `json:"partial"`
}
func AttemptCost(p *config.Prices, a Attempt) (Cost, *config.Price) // price applied, nil if none
type CostSummary struct {
	Currency     string  `json:"currency"`
	UnitTokens   int64   `json:"unit_tokens"`
	Amount       float64 `json:"amount"`
	Excluded     int64   `json:"excluded"` // requests without a price or with non-reported tokens
}
// Attempt gains Price *config.Price `json:"price,omitempty"`; Request gains Cost *Cost `json:"cost,omitempty"`
// Service gains Cost *CostSummary `json:"cost,omitempty"` and PreviousCost []CostSummary `json:"previous_cost,omitempty"`
// Target gains Cost *CostSummary `json:"cost,omitempty"`; Counters (task 2) carry the per-target and service summaries
```

- [ ] **Step 1: Scrivi i test**

- `TestAttemptCost`: con `unit_tokens: 1000000`, tariffa `{prompt: 0.10, completion: 0.50}` e 2.000.000 / 1.000.000 token `reported`, il costo è 0.70, non parziale.
- `TestCostWithoutPrice`: un modello senza tariffa dà costo `partial` e `Service.Cost.Excluded == 1`, mai `Amount` 0 non parziale.
- `TestCostPartialTokens`: con token `partial` il tentativo non entra nel calcolo (la spec ammette solo i token `reported`): la richiesta ha costo `partial` e conta in `Excluded`.
- `TestTargetCost`: due richieste su due target danno ciascuno il proprio `Cost` in `/stats`, e la somma coincide con `Service.Cost`.
- `TestPriceChangeKeepsHistory`: una richiesta con tariffa A, poi un reload con tariffa B e una seconda richiesta: il totale è A + B, non 2B.
- `TestCurrencyChange`: con `currency` da EUR a USD, il totale in EUR passa in `PreviousCost` e quello nuovo riparte da 0. Lo stesso vale se cambia solo `unit_tokens`, e nel ripristino da uno snapshot con valuta o unità diverse (lo snapshot conserva entrambe).
- `TestNoPricesNoCost`: senza `prices`, `/stats` non ha campi di costo.

- [ ] **Step 2: Verifica che falliscano**

Run: `go test ./internal/metrics ./internal/server`
Expected: FAIL.

- [ ] **Step 3: Implementa**

- Il proxy, a tentativo concluso, calcola `AttemptCost` con le tariffe dello snapshot di config della richiesta e salva la tariffa nel tentativo. `Cost` porta valuta e unità.
- `Finish` somma il costo nel riepilogo con la stessa valuta e la stessa unità: quello corrente se coincidono, altrimenti la voce corrispondente di `PreviousCost`, creata se manca. Una richiesta partita prima di un reload che cambia valuta non mescola le valute: `TestCurrencyChangeDuringRequest` lo verifica con una richiesta in corso durante il reload.
- Lo snapshot del task 2 include costi e valuta.
- Il task 3 si aggiorna: l'evento JSONL include `cost` della richiesta e `price` di ogni tentativo, con valuta e unità; `TestEventsOneLinePerRequest` lo verifica con le tariffe attive.
- La dashboard mostra "Spesa stimata" con la valuta, "parziale" e il numero di richieste escluse; mai la parola "fattura".

- [ ] **Step 4: Verifica e commit**

Run: `go test -race ./...`
Expected: PASS.

```bash
git add internal
git commit -m "✨ Estimate costs from manual prices, keeping the price applied to each attempt"
```

### Task 5: Documentazione, misure e merge

**Files:**
- Modify: `README.md`, `examples/gollmd.yaml`, `docs/misure/baseline.md`

- [ ] **Step 1: README ed esempio**

- **Nuova sezione "Storico e costi":**
  - percorsi consigliati su systemd (`/var/lib/gollmd/`);
  - frequenza delle scritture e consumo della SD;
  - cosa sopravvive a un riavvio;
  - comportamento con disco pieno;
  - costi come stima.
- La tabella dei campi aggiunge `storage.*` e `prices`.
- La sezione "Possibili estensioni" toglie lo snapshot, ora realizzato.
- **Esempio:** le due sezioni commentate.

- [ ] **Step 2: Misure**

Run: `make build && go run ./tools/loadtest -label fase5-off -clients 10`, poi la stessa prova con `-label fase5-on -extra-yaml` che attiva snapshot, eventi e tariffe in una directory temporanea.
Expected: `rps` entro il 5% fra le due righe.

Run: `memtest` con prompt da 4096 e 204800 byte su `main` senza storage (il parser della fase 4 rifiuta `storage`), poi sul ramo senza storage e con storage attivo tramite `-extra-yaml`.
Expected: nessun `incomplete stream`; picchi sul ramo entro +2 MiB da quelli su `main`, con e senza storage.

Annota tutto in `docs/misure/baseline.md`.

- [ ] **Step 3: Verifica e commit**

Run: `make check`
Expected: PASS.

```bash
git add README.md examples/gollmd.yaml docs/misure
git commit -m "📝 Document history and cost estimates and record phase 5 measurements"
```

- [ ] **Step 4: Revisione Codex e merge**

Run: `codex exec review --base main`. Correggi i rilievi fondati e riporta all'utente quelli corretti e quelli respinti.

```bash
git switch main
git merge --no-ff fase-5-storico -m "🔀 Merge phase 5: history and cost estimates"
```
