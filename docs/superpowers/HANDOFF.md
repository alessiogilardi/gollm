# Handoff · piano di miglioramento di gollm

Sessione del 21–22 dicembre 2026. **Fasi 0–3** pushate (`v0.0.0`–`v0.3.0`). **Fase 4** unita in `main` il 22 dicembre (`645a308`), non pushata. La **fase 5 è annullata** dall'utente il 22 dicembre: storico e costi, se serviranno, saranno un componente separato che legge quello che gollm già espone (`/stats`, `/metrics`, `--access-log`). Il piano è concluso.

## Fase 0: esito

- Domande aperte risolte: esecuzione nativa, documentazione committata su `main` prima del ramo.
- Differenze dal piano, dopo quattro giri di revisione Codex:
  - `release-assets.yml` separato e riavviabile a mano;
  - concurrency a livello di workflow;
  - `parse_squash_commits = false`;
  - il job di rilascio salta se `main` è andato avanti, invece di `git reset --hard`;
  - `trailing-whitespace` esclude i `.go`.
- Le stesse correzioni valgono per il template Python di `py-project-creator`, che non è stato toccato.
- Da fare dopo il push dell'utente: verificare `v0.0.0` sul remoto e la PR di prova con un test rotto, se l'utente la autorizza.

## Fase 4: esito

- Unita in `main` con `645a308` (`--no-ff`), non pushata. Il push di `main` rilascerebbe `v0.4.0`.
- Nuove funzioni:
  - **cooldown:** gestiti solo dal router, per provider e modello, con la causa; `/stats` mostra `cooldown_active` e `cooldown_until`;
  - **`when_all_cooling: refuse`:** 429 o 503 `all_targets_cooling` immediato, con `Retry-After`;
  - **alias vincolati:** non passano mai al secondo target;
  - **`server.passthrough`;**
  - **`unsupported`** (`images`, `tools`): risposta 400 `no_compatible_target`;
  - **`server.clients`:** applicazioni con nome, conteggi in `/stats` e nella sezione "Applicazioni" della dashboard, nessuna metrica Prometheus per decisione dell'utente;
  - **`server.protect_monitoring`:** `/stats` e `/metrics` solo con la chiave del gateway, con login nella dashboard;
  - **`providers.*.headers`:** header statici con elenco di vietati; i redirect dei provider non vengono più seguiti (classe `redirect`);
  - **`/readyz`;**
  - **ID della richiesta** in coda a ogni errore del gateway.
- Misure, macOS, rispetto alla v0.3.0:

  | Misura | v0.3.0 | Fase 4 |
  |---|---|---|
  | memtest 4 KiB | 26,1 MB | 26,7 MB |
  | memtest 200 KiB | 53,8 MB | 53,8 MB |
  | loadtest (rps) | 223,1 | 223,2 |

  Tutte le risposte sono complete. Sul Pi non misurata.
- Codex, tre passaggi sull'intero ramo:
  - **corretti:**
    - `Idempotency-Key`, `X-Idempotency-Key` e `X-Request-ID` vietati negli header;
    - `last_cooldown_until` riportato all'ultimo cooldown registrato;
    - nomi di client che coincidono con proprietà JavaScript;
  - **respinto:** un modello chiamato letteralmente `_other` non mostra il cooldown in `/stats` (stessa classe della collisione di etichette della fase 2).
- Scelte di Claude da confermare (elenco completo nel resoconto della fase):
  - **header vietati in più:** `Accept-Encoding`, `Content-Encoding` ed `Expect`;
  - **`/readyz` per alias vincolati:** giudicati dal primo target;
  - **turno del round-robin:** uno per combinazione di capacità richieste;
  - **riconoscimento di immagini e tool:** scorrendo i byte JSON, non decodificando;
  - **nomi di client:** non possono iniziare con `_`;
  - **401:** contati sotto `_default`;
  - **`/readyz`:** mostra senza chiave i nomi degli alias non serviti.
- Controllo nel browser del login della dashboard: non fatto, l'utente non usa `protect_monitoring`.
- Imprecisioni rimandate (32): le principali sono
  - soglie di tempo strette nei test;
  - un costo doppio di analisi per chiavi JSON con escape;
  - il limite di 1000 cooldown che ora conta di più;
  - alcune formulazioni nel README.
- Fase 5 annullata: vedi sopra.

## Fase 3: esito

- Unita in `main` con `253641b` (`--no-ff`) e pushata: rilascio `v0.3.0`.
- Nuova configurazione:
  - `server.max_concurrent`: 503 `gateway_busy` immediato, metrica `gollm_admitted_requests`;
  - `server.body_timeout`: 408 `body_timeout`;
  - limite di 256 byte sui nomi modello non configurati (400 `model_too_long`);
  - timeout per provider (`providers.*.timeouts`), ereditati campo per campo dal globale.
- Memoria:
  - con una richiesta da 200 KiB e 2 tentativi, −38,9% di byte allocati (obiettivo −20%);
  - throughput entro il 5% in tutte le configurazioni.
- **Criterio di uscita non raggiunto:** picco con 50 prompt da 200 KiB a 54–55 MB senza `GOMEMLIMIT`, contro 50 MiB. Soglia invariata, compromesso registrato in `docs/misure/baseline.md`:

  | Impostazione | Picco | CPU in più |
  |---|---|---|
  | `GOGC=50` | 50,0 MiB | +14% |
  | `GOGC=20` | 47,1 MiB | +53% |

  - Il picco si forma durante lettura e serializzazione delle richieste. L'approccio 2 della spec (riscrivere solo il campo `model`) non è stato tentato.
  - La revisione finale ha scoperto che il transport HTTP teneva in memoria il corpo inviato per tutto lo stream. Ora viene liberato (prova da 16 MiB: da +16,1 a +0,1 MiB), ma il picco di memtest non cambia.
- Prova di pressione con 50 prompt da 1 MiB:
  - senza limite, picco di 163 MB;
  - con `max_concurrent: 10`, picco di 54 MB, con 10 richieste accettate e 40 rifiutate.
  - Sul Pi è `max_concurrent` a evitare l'arresto per memoria esaurita, non `GOMEMLIMIT`.
- Codex: due passaggi sull'intero ramo, nessun rilievo. I rilievi trovati durante i task sono stati corretti dai subagent.
- Scelte di Claude da confermare:
  - **401 e 503 prima della lettura del corpo:** rispondono subito anche a un client che sta ancora caricando, ma chiudono la connessione.
  - **Passthrough sopra i 256 byte:** rifiutato anche se il modello è in config; resta l'alias.
  - **Buffer preallocato:** al massimo 256 KiB. Una connessione ferma tiene al massimo 256 KiB per `body_timeout`.
  - **Avvio di `body_timeout`:** dopo autenticazione e ammissione.
  - **Rifiuto per tempo scaduto:** il limite di tempo sulla lettura resta attivo, per limitare la lettura del corpo rimasto.
- Da fare dall'utente:
  - scegliere se impostare `max_concurrent` e `GOGC` nel servizio.
- Imprecisioni rimandate (22): elenco completo nel resoconto della fase. Le principali:
  - test con soglie di tempo strette che possono fallire su una CI lenta;
  - un memtest in cui tutte le richieste vengono rifiutate termina con successo;
  - `TimeoutsFor` dà zero su un `Config` non creato da `Parse`;
  - alcune formulazioni in `baseline.md`.
- Misura sul Pi (aarch64), fatta il 22 dicembre: picco a 200 KiB 42,9 MB senza `GOMEMLIMIT`, quindi sul Pi il criterio di uscita è rispettato. Dettagli in `docs/misure/baseline.md`.
- Prossima fase: 4.

## Fase 2: esito

- Unita in `main` con `cb97631` (`--no-ff`) e pushata: rilascio `v0.2.0`.
- Memtest finale: 50/50 risposte complete con entrambi i prompt; RSS a fine prova 26,6 MB a 4 KiB e 58,6 MB a 200 KiB.
- Il picco a 200 KiB supera di 4,1 MB la riga della fase 1. In 10 misure alternate però il codice di partenza dà 57,7 MB e HEAD 57,1 MB.
- loadtest: 222 rps con `/stats` letto ogni secondo e 221 rps con `--access-log`, contro 215 e 214 della fase 1.
- Revisione finale del ramo senza problemi critici o importanti.
- Correzioni da revisioni e Codex:
  - **chiusura della connessione dopo un 413**, persa dietro il wrapper;
  - **motivo del rifiuto 401** registrato;
  - **errore nello stream:** resta errore anche se il client se ne va;
  - **classe `http_4xx`** per i 4xx inoltrati;
  - **upload interrotto:** esito `canceled`, ma il client riceve comunque il 400;
  - **primo byte** registrato solo dopo una scrittura riuscita;
  - **risposta completa:** resta `success` anche se il client chiude subito dopo;
  - **panic:** registrato come `interrupted`;
  - **flush fallito:** conta come client uscito;
  - **copertura dei token** in base al formato reale della risposta;
  - **ID del provider:** tagliato a 128 byte e copiato.
- Scelte di Claude da confermare:
  - **alias configurati come `_none`, `_passthrough` o `_other`** condividono la serie con l'etichetta di sistema. Codex lo ha segnalato quattro volte ed è stato respinto ogni volta, perché la spec fissa quei nomi. Se l'utente vuole separarli, serve una codifica.
  - **`recent[].status`:** per i fallimenti dopo gli header ora mostra lo stato ricevuto, per esempio 200, invece di 0. È documentato nel README.
  - **fallimenti della fase 1 senza classe propria:** 2xx senza dati e connessione persa dopo gli header vanno in `network`.
- Da fare dall'utente: il controllo visivo della dashboard in un browser.
- Imprecisioni rimandate:
  - costanti condivise per gli stati dei consumi;
  - test mancanti:
    - annullamento durante l'invio;
    - motivi `bad_json` e `missing_model`;
    - rapporto di copertura sotto 1 e su SSE;
    - sovrapposizione garantita nel test di carico;
  - `Seq` e `LatencyMS` calcolati in due punti;
  - "cannot encode" in `network`;
  - il wrapper nasconde `ReaderFrom` e `Pusher`;
  - `aliasPassthrough` non usato;
  - return anticipato nel blocco di copertura;
  - nome del modello passthrough non limitato nel log;
  - scrittura sincrona su stderr;
  - focus della tastiera perso a ogni aggiornamento della dashboard;
  - espressione regolare contro `innerHTML` troppo stretta;
  - la dashboard non mostra `evicted_requests`;
  - `Window` descrive solo la durata totale;
  - formulazioni in `baseline.md`;
  - un ID tutto di byte di continuazione diventa vuoto;
  - `MaxResponseHeaderBytes` del transport resta a 10 MiB.
- Prossima fase: 3, memoria, concorrenza e timeout per provider.

## Fase 1: esito

- Unita in `main` con `c62254d` (`--no-ff`) e pushata: rilascio `v0.1.0`.
- Baseline in `docs/misure/baseline.md`. Il confronto finale con memtest dà 26,3 MB a 4 KiB e 57,1 MB a 200 KiB, con 50/50 risposte complete. Il secondo valore è +5,4% sulla mediana, accettato perché sta dentro l'intervallo misurato.
- Revisione finale del ramo pulita. Codex ha fatto cinque giri; ho corretto:
  - il riconoscimento del tipo SSE e di BOM e `\r`;
  - il limite dei 64 KiB, ora deciso dalla posizione;
  - l'attesa inutile oltre il limite;
  - la scansione quadratica del preambolo;
  - i controlli di completezza di memtest e loadtest;
  - la verifica del failover nel loadtest.
- Rilievi Codex respinti, con il costo se la scelta è sbagliata:
  - **un `data:` seguito da un blocco:** conta come primo dato. Il blocco successivo lo copre `idle`. Costo: con `idle: 0s` la richiesta resta appesa;
  - **memoria di `loadtest -duration`:** tiene tutti i campioni, nel processo del generatore e non in quello misurato. Costo: le prove di molte ore vorranno un campionamento limitato;
  - **chiave `error` scritta con escape:** non la riconosce. Costo: un errore scritto così risulta un successo;
  - **400 con il corpo bloccato:** passa al provider successivo, come già faceva prima della fase 1 quando la connessione cadeva. Costo: un cooldown e un tentativo in più;
  - **scenario `interrupt` con pochissime richieste:** può non iniettare interruzioni. Con i valori predefiniti le inietta sempre;
  - **errore nello stream dopo che il client è uscito:** conta lo stesso come errore del provider;
  - **failover nel loadtest:** il controllo confronta i totali, quindi due errori di instradamento che si compensano passano inosservati.
- Imprecisioni rimandate, ancora aperte:
  - i test non fissano le stringhe esatte delle cause;
  - nessun test per una risposta JSON 2xx silenziosa;
  - il log del taglio idle mostra `context canceled` invece della causa;
  - nel peggiore dei casi restano trattenuti fino a 72 KiB;
  - l'esenzione dal cooldown per `no data before end` passa dallo stato;
  - il test di uscita del client non verifica che la richiesta upstream venga annullata;
  - il test dei timer dura circa 8 s;
  - manca un benchmark con `"error":null` in ogni chunk;
  - memtest non pulisce la cartella temporanea;
  - mancano limiti e gestione dei segnali in loadtest;
  - in `baseline.md` mancano `make build` e i parametri predefiniti degli strumenti, e l'heap da 33 a 41 MB non è commentato;
  - gli script che generano le tabelle della baseline non sono nel repo;
  - `countEvents` è duplicato nei due strumenti;
  - il commento di `failoverExercised` dice "esattamente una volta" ma il codice confronta solo i totali.
- Prossima fase: 2, tracciamento delle richieste.

## Stato

- **Su `main`, committati** (non pushati: `main` è 2 commit avanti a `origin/main`):
  - `09438e5`: `docs/obiettivi.md` (obiettivi P1–P4, F1–F5) e il link nel README;
  - `508e143`: `AGENTS.md` (vincoli e regole, per ogni agente) e `CLAUDE.md` (importa `AGENTS.md` e aggiunge la revisione con Codex).
- **Non committati:**
  - `docs/obiettivi.md`, modificato: aggiunti F6–F11, la sezione "5. Infrastruttura" con I1 e la fase 0 nella sequenza, e il rilascio automatico dai gitmoji;
  - `docs/superpowers/`: le sei spec, i sei piani e questo file.
- Nessun codice è stato modificato.

## Documenti

| Fase | Contenuto | Spec | Piano |
|---|---|---|---|
| 0 | CI e rilasci (I1) | `specs/2026-12-21-fase0-ci-rilasci-design.md` | `plans/2026-12-21-fase0-ci-rilasci.md` |
| 1 | Misure, timeout, errori nello stream (P1, P4, F6) | `specs/…fase1-misure-stabilita-design.md` | `plans/…fase1-misure-stabilita.md` |
| 2 | Tracciamento delle richieste (F1, F2, F10, F4 parte) | `specs/…fase2-tracciamento-design.md` | `plans/…fase2-tracciamento.md` |
| 3 | Memoria, concorrenza, timeout per provider (P2, P3, F7) | `specs/…fase3-memoria-carico-design.md` | `plans/…fase3-memoria-carico.md` |
| 4 | Routing, client, monitoraggio, header, `/readyz` (F3, F4, F8, F9, F11) | `specs/…fase4-routing-operativita-design.md` | `plans/…fase4-routing-operativita.md` |
| 5 | Snapshot, eventi JSONL, costi (F5) | `specs/…fase5-storico-costi-design.md` | `plans/…fase5-storico-costi.md` |

Le fasi vanno in ordine: ogni piano presuppone il codice delle fasi precedenti. La fonte dei criteri di accettazione è `docs/obiettivi.md`; le spec aggiungono nomi, default e decisioni.

## Decisioni dell'utente

- **Rilasci come nei suoi progetti Python** (skill `py-project-creator`):
  - python-semantic-release con parser emoji, action fissate per SHA, dependabot;
  - hook con `prek` per gitmoji e niente `Co-authored-by`.
  - A ogni push su `main` la versione si calcola dai gitmoji; esce una versione solo se un commit la richiede.
- **`timeouts.first_data` attivo di default a 30s**, anche se cambia il comportamento per i provider lenti a inviare il primo token. `timeouts.idle` resta spento.
- **Tutte le mancanze proposte entrano nel piano** (F6–F11 e I1).
- **Si procede con tutte le fasi** ("vai con tutto").

## Scelte di Claude da far confermare in lettura

Sono segnate nelle spec come *[scelta di Claude]*. Le principali:

- **Configurazione e default:**
  - `releaserc.toml` al posto di `pyproject.toml`: l'action v10.7.0 ha l'input `config_file`, verificato;
  - `server.max_concurrent` e `server.protect_monitoring` spenti di default.
- **Comportamento:**
  - L'ID del provider passa da `X-Request-Id` a `X-Upstream-Request-ID`.
  - Una risposta 2xx senza dati fa scattare il failover (`no data before end`).
  - Il commit che introduce `first_data` usa 💥, così compare fra le Breaking Changes.
  - Il gateway non segue i redirect dei provider.
  - Un alias vincolato (`priority` senza failover) non passa mai a un altro target.
- **Sicurezza:**
  - `/stats` e `/metrics` protetti accettano solo la chiave del gateway, non quelle dei client.
  - Due chiavi con lo stesso valore sono un errore di configurazione.
- **Fase 5:** alla chiusura, 2 s per gli eventi e 1 s garantito per l'ultimo snapshot.
- **Lacune documentate invece di colmate:**
  - heap e goroutine del gateway non si misurano da fuori senza un endpoint di debug, che non si aggiunge;
  - la prova di pressione sulla memoria passa alla fase 3.

## Domande aperte per l'utente

1. **Modo di esecuzione.** Raccomandazione: nativo per la fase 0, subagent-driven dalla fase 1, che tocca il percorso delle richieste.
2. **Commit della documentazione non committata.** Proposta: un commit `📝` su `main` prima di creare il ramo `fase-0-ci`.

## Come riprendere

1. Leggi `CLAUDE.md`, `AGENTS.md`, la spec e il piano della fase 0.
2. Fai le due domande aperte, se l'utente non ha già risposto.
3. Esegui il piano con `superpowers:executing-plans` (nativo) o `superpowers:subagent-driven-development`.
4. A fine fase: `make check`, poi `codex exec review --base main`. Riporta all'utente i rilievi corretti e quelli respinti con il motivo, poi fai il merge con `git merge --no-ff` e un messaggio gitmoji.
5. Push solo su richiesta dell'utente.

## Note pratiche

- **Codex CLI:**
  - revisione delle modifiche: `codex exec review --uncommitted` o `--base main`, con `-o <file>` per salvare l'esito (richiede fino a 10 minuti);
  - revisione di documenti: `codex exec -s read-only -o <file> "<istruzioni>"`.
- **`gh` non è installato in locale.** Per gli SHA delle action usa `git ls-remote --tags <repo>` o `curl` su `raw.githubusercontent.com`.
- **Convenzioni dei commit:**
  - gitmoji, con la skill `commit-moji`, senza `Co-authored-by`;
  - la storia vecchia usa `feat:`/`docs:`, gli ultimi commit già i gitmoji.
- **Misure di riferimento** (macOS ARM64, Go 1.27.5, revisione `5aaf3f0`):

| Variante | RSS |
|---|---|
| a riposo | 12,5 MiB |
| 50 stream, prompt da 4 KiB | 25,9–26,4 MiB |
| 50 stream, prompt da 200 KiB | 56,7–59,2 MiB |
| prompt da 200 KiB, con `GOGC=50` | 50,8–51,6 MiB |
| prompt da 200 KiB, con `GOMEMLIMIT=40MiB` | 48,4–49,4 MiB |
| prompt da 200 KiB, buffer preallocato e corpo rilasciato prima dello stream | 51,6–54,0 MiB |

  Il binario pesa circa 7,4 MiB. `deploy/gollmd.service` imposta già `GOMEMLIMIT=48MiB`.
- **Gara del timer degli header** (`internal/proxy/proxy.go`, `send`): è possibile leggendo il codice, ma non si è riprodotta in 82.000 richieste. La correzione è il task 1 della fase 1.
