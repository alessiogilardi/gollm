# Fase 1 · Misure e stabilità (P1, P4, F6)

**Obiettivi di riferimento:** P1, P4 e F6 in [obiettivi](../../obiettivi.md), che resta la fonte dei criteri di accettazione. **Stato:** approvato dall'utente ("vai con tutto"); le scelte marcate *[scelta di Claude]* sono da verificare in lettura.

## Perché

Prima di ottimizzare servono misure ripetibili. Prima di aggiungere tracciamento serve un percorso di inoltro che non resti bloccato. Oggi:

- `memtest` esce con 0 anche quando gli stream falliscono;
- un provider che invia 200 e poi tace tiene la richiesta aperta finché il client non se ne va;
- un errore inviato dentro uno stream 200 conta come successo.

## Obiettivi

- `memtest` fallisce se le risposte complete non coincidono con quelle avviate, e misura anche JSON.
- Uno strumento di carico misura richieste/s, percentili e ritardo aggiunto dal gateway, confrontato a coppie con l'accesso diretto.
- Benchmark Go per parsing, `buildBody`, usage e registrazione delle metriche.
- Una baseline salvata in `docs/misure/` con lo schema della sezione 7 degli obiettivi.
- Nessuna attesa indefinita sul percorso upstream: prima degli header, prima del primo dato, durante lo stream, nella lettura dei corpi di errore.
- La gara fra il timer degli header e la risposta non provoca più panic.
- Gli errori dentro uno stream 200 producono un tentativo fallito.

## Non obiettivi

- Ottimizzazioni di memoria (fase 3).
- ID di richiesta ed esiti per richiesta logica (fase 2).
- Misure sul Pi: la fase produce gli strumenti, la misura sul Pi è un passo manuale riportato nella baseline.

## Anti-obiettivi

- Un timeout di inattività attivo di default: `idle` resta spento, perché interromperebbe gli stream lenti già avviati di chi aggiorna senza cambiare la config.

**Cambio di comportamento accettato:** `first_data` è attivo di default a 30s per scelta dell'utente. Un provider che invia gli header subito e il primo dato dopo più di 30 secondi oggi funziona, e dopo l'aggiornamento fallisce (con failover, se configurato). README e note di rilascio lo segnalano. L'esempio di config lo porta a 60s, come `stream_header`.
- Commenti SSE inoltrati prima di sapere se il provider risponde davvero, cosa che renderebbe impossibile il failover.

## Approcci considerati

Per i timeout dopo gli header:

1. **Un timer per fase riarmato sul contesto della richiesta upstream (scelto).** Come oggi per gli header: `time.AfterFunc` annulla il contesto con una causa diversa per fase. Nessuna goroutine in più per richiesta, e la causa distingue i casi nei log e nelle metriche.
2. **Deadline di lettura sulla connessione.** Più preciso, ma il trasporto HTTP non espone la connessione del corpo della risposta senza un `DialContext` personalizzato.
3. **Goroutine di lettura con canale e `select` sul timeout.** Semplice da ragionare, ma una goroutine e un canale per blocco letto sul percorso più frequente.

Per gli strumenti di misura:

1. **`memtest` esteso per la RSS e un nuovo `tools/loadtest` per throughput e latenza (scelto).** Responsabilità separate, e `memtest` resta compatibile con il README.
2. Un unico strumento con sottocomandi: meno file, ma flag e output si mescolano.

## Decisioni

**Configurazione** (sezione `timeouts`):

| Campo | Default | Significato |
|---|---|---|
| `first_data` | `30s` (deciso dall'utente) | Attesa dopo gli header fino al primo dato utile. Se la risposta ha `Content-Type: text/event-stream`, il dato utile è il primo evento `data:`; i commenti (righe che iniziano con `:`) e le righe vuote non contano. Per ogni altra risposta conta il primo byte. |
| `idle` | `0s` (spento) | Silenzio massimo fra due letture durante l'inoltro. Si rinnova a ogni lettura e si sospende mentre il gateway scrive al client, così un client lento non viene scambiato per un provider bloccato. |

`first_data` deve essere positivo; `idle` può essere 0. **Regola di precedenza** *[scelta di Claude]*: la regola SSE dipende dal `Content-Type` della risposta, non dal campo `stream` della richiesta. Uno stato non riprovabile (per esempio 400) si inoltra come oggi al primo byte, senza attendere un evento `data:`. Così una risposta JSON a una richiesta in streaming funziona ancora (`TestFailoverBeforeFirstByte`).

**Commenti SSE prima del primo dato:** trattenuti fino a 64 KiB e inoltrati insieme al primo evento. Oltre il limite il tentativo fallisce con causa `no data before limit`, e il failover resta possibile.

**Corpi di errore:** la lettura dei corpi 4xx/5xx riprovabili, già limitata a 64 KiB, ha un limite di 2 secondi. Il valore è una costante, non un'opzione *[scelta di Claude]*. Allo scadere si chiude la connessione e si passa al target successivo.

**Cause e cooldown:**

| Causa | Codice | Cooldown |
|---|---|---|
| Header oltre il timeout | `timeout waiting for response headers` | come i timeout di oggi |
| Primo dato oltre `first_data` | `timeout waiting for the first data` | come i timeout di oggi; failover possibile, perché il client non ha ricevuto nulla |
| Corpo 2xx finito senza dati (nessun evento `data:` in SSE, nessun byte altrimenti) | `no data before end` | nessuno; failover possibile, come chiede P4 per il corpo vuoto |
| Silenzio oltre `idle` | `idle timeout` | come uno stream interrotto: connessione al client chiusa, nessun failover |

**Gara del timer:** se `timer.Stop()` restituisce falso, il tentativo è un timeout anche quando `client.Do` ha restituito una risposta: si chiude il corpo e si registra il timeout. `err` non viene mai dereferenziato se è nil.

**F6 · Errori nello stream:** nuovo metodo `tailBuffer.streamError() bool` *[scelta di Claude]*:

- Per SSE esamina le righe `data:` complete contenute nella coda; ignora la prima riga se la coda inizia a metà evento.
- Per JSON esamina l'intero corpo solo se è contenuto tutto nella coda.
- Decodifica ciascun oggetto come `map[string]json.RawMessage` e controlla il solo livello superiore: un errore annidato, come `{"metadata":{"error":{}}}`, non conta.
- `"error"` deve avere come valore un oggetto non nullo. Il valore stringa di `finish_reason` non conta. Con risposta 2xx e errore trovato, il tentativo registra `Error = "upstream stream error"` e il target va in cooldown di errore. Il corpo inoltrato resta invariato e la connessione si chiude normalmente: il client ha già ricevuto l'evento di errore.

**Strumenti:**

- `memtest` aggiunge `-mode sse|json` (default `sse`) e termina con codice 1 se le risposte complete sono meno di quelle avviate. Uno stream è completo se contiene tutti i `chunks` eventi più `[DONE]`, non solo il suffisso finale. Il simulatore registra la concorrenza massima raggiunta, che `memtest` stampa.
- `tools/loadtest`:
  - **Flag:** `-bin`, `-label` (commit o descrizione del binario, scritta nel risultato al posto di `git rev-parse`, perché `-bin` può venire da un'altra revisione), `-mode sse|json`, `-clients`, `-requests` oppure `-duration` (prova di stabilità a cicli di carico e riposo), `-prompt`, `-chunks`, `-chunk-delay`, `-first-delay`, `-poll-stats` (intervallo di lettura di `/stats` e `/metrics`; 0 = nessuna) e `-scenario ok|fail429|timeout|interrupt`.
  - **Funzionamento:** avvia un simulatore locale e `gollmd`, e alterna richieste dirette e tramite gateway con payload equivalenti. Nei scenari di failover il percorso diretto chiama il provider che risponde bene, quindi la differenza misura il costo del failover per il client *[scelta di Claude]*.
  - **Output:** una riga JSON con etichetta, sistema operativo, architettura, versione Go, `GOGC`/`GOMEMLIMIT`, richieste avviate e completate, concorrenza massima al simulatore, richieste/s, p50/p95/p99 di primo byte e totale per i due percorsi, p95 delle differenze a coppie, CPU utente e di sistema di `gollmd` (da `ProcessState` alla chiusura), RSS di `gollmd` all'inizio e alla fine di ogni ciclo di riposo (campionata con `ps` come in `memtest`). Heap vivo, goroutine e connessioni richiederebbero un endpoint di debug: la fase non lo aggiunge, e la baseline registra la lacuna rispetto a P1 *[scelta di Claude]*.
  - **Uscita:** codice 1 se una risposta è incompleta, salvo lo scenario `interrupt`, dove l'interruzione è attesa.
  - **Fuori fase:** le pause del GC si raccolgono a mano con `GODEBUG=gctrace=1`, documentato nella baseline; non sono automatizzate in questa fase.
- Benchmark in `internal/proxy/bench_test.go` e `internal/metrics/bench_test.go`, su corpi da 4 KiB e 200 KiB.
- Baseline: `docs/misure/baseline.md` con la tabella della sezione 7 degli obiettivi, compilata su questa macchina con il commit di partenza della fase. Una riga vuota per il Pi, da compilare a mano.

**Documentazione:** README aggiornato (tabella dei campi, decisione "Timeout solo sugli header" riscritta, riga sugli errori nello stream) ed `examples/gollmd.yaml` con i due nuovi campi commentati.

## Lasciato a chi implementa

- La struttura interna di `loadtest`.
- Il formato della baseline oltre alle colonne fissate.
- Come esprimere la causa nei test, purché le stringhe pubbliche siano quelle della tabella.

## Accettazione

- Quelle di P1, P4 e F6 negli obiettivi.
- `make check` verde.
- `memtest` prima/dopo con prompt da 4096 e 204800 byte, senza `incomplete stream`, e RSS di picco entro ±5% della baseline.
- Dopo 1000 tentativi con timeout scaduti, le goroutine tornano al valore iniziale ±2.
