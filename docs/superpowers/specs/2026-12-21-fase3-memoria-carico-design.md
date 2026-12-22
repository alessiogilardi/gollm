# Fase 3 · Memoria e carico (P2, P3, F7)

**Obiettivi di riferimento:** P2, P3 e F7 in [obiettivi](../../obiettivi.md). **Stato:** approvato dall'utente ("vai con tutto"); le scelte marcate *[scelta di Claude]* sono da verificare in lettura.

## Perché

Con 50 stream da 200 KiB il picco è di circa 57 MiB contro un obiettivo di 50. Nulla impedisce a molte richieste grandi di sommarsi oltre la RAM del Pi. Inoltre i timeout sono globali, mentre i provider hanno tempi molto diversi.

## Fatti misurati (revisione degli obiettivi, macOS ARM64, 3 prove)

| Variante | Picco con 50 stream da 200 KiB |
|---|---|
| Attuale | 56,7–57,3 MiB |
| Buffer preallocato e corpo rilasciato prima dello stream | 51,6–54,0 MiB |
| `GOGC=50` | 50,8–51,6 MiB |
| `GOMEMLIMIT=40MiB` | 48,4–49,4 MiB |

Durante lo stream restano vivi il corpo serializzato e la mappa dei campi.

*Correzione a fine fase:* il corpo serializzato non resta vivo solo attraverso `res.Request`: il `Transport` di `net/http` tiene la richiesta in uscita, con `Body` e `GetBody`, fino alla fine della risposta. Azzerare `res.Request` non basta; serve un corpo che il gateway possa svuotare prima dell'inoltro (vedi `heldBody` in `internal/proxy` e la sezione «Fase 3» di `docs/misure/baseline.md`).

## Obiettivi

- Meno byte allocati per richiesta grande: almeno il 20% in meno, misurato con i benchmark di fase 1 fra l'inizio e la fine di questa fase, quindi con il tracciamento della fase 2 già presente in entrambe le misure.
- Un tetto opzionale alle richieste attive, con rifiuto immediato e senza contattare i provider.
- Un client lento nell'inviare il corpo non tiene occupato un posto all'infinito.
- Nomi modello di lunghezza limitata.
- Timeout per provider.

## Non obiettivi

- Riscrittura JSON in streaming, finché i profili non la giustificano.
- Code di attesa.

## Anti-obiettivi

- Ridurre la RSS rifiutando carico.
- Ottimizzazioni che peggiorano il throughput oltre il 5%.
- Cambiare il contenuto semantico del corpo inoltrato.

## Approcci considerati

Per la memoria:

1. **Copie ridotte e rilascio anticipato, poi `GOMEMLIMIT` documentato (scelto).** Lettura con capacità da `Content-Length`; corpo serializzato riusato fra tentativi identici; `req.fields` e `res.Request` rilasciati prima dell'inoltro. Il limite del runtime resta una scelta di chi installa.
2. **Riscrittura mirata del solo campo `model` senza decodificare la mappa.** Meno copie, ma va gestita a mano la semantica dei campi duplicati e degli escape. È da tentare solo se il profilo lo chiede: resta un esperimento condizionale nel piano.
3. **`GOMEMLIMIT` impostato dal binario.** Raggiunge la soglia oggi, ma nasconde il costo CPU e decide al posto di chi installa.

Per il limite di concorrenza:

1. **Contatore atomico confrontato con il limite della config corrente (scelto).** Funziona con il reload senza ricostruire nulla. È un contatore distinto, `admitted`, da `inflight` della fase 2: conta solo le richieste autenticate e ammesse, così le richieste rifiutate prima non occupano posti. Esposto come `gollm_admitted_requests`.
2. Semaforo a canale: va ricreato a ogni reload che cambia il limite.

## Decisioni

**Configurazione nuova:**

| Campo | Default | Significato |
|---|---|---|
| `server.max_concurrent` | `0` (nessun limite) | Richieste di chat attive oltre le quali il gateway risponde subito 503 |
| `server.body_timeout` | `30s` | Tempo massimo per ricevere il corpo della richiesta |
| `providers.*.timeouts` | assente | Stessi campi di `timeouts`; ciascuno vale per il provider e quelli assenti ereditano il globale |

Il limite di concorrenza è spento di default *[scelta di Claude: la decisione era aperta per l'utente; spento rispetta le installazioni esistenti]*.

**Risposta al limite:** 503 con `{"error":{"type":"server_error","code":"gateway_busy",...}}` e `Retry-After: 1`. Esito `rejected`, classe locale `gateway_busy`, zero tentativi.

**Controllo del limite:** dopo l'autenticazione e prima della lettura del corpo, nel middleware di fase 2. Il posto si libera in un `defer`, quindi anche dopo un errore di parsing, un timeout o un panic.

**Corpo:** `http.ResponseController.SetReadDeadline` prima della lettura e azzerato dopo. Allo scadere la risposta è 408 con codice `body_timeout`.

**Nomi modello:** il limite di 256 byte vale solo per i nomi che non sono alias configurati, cioè per il passthrough e i modelli sconosciuti. Gli alias e i modelli in config non cambiano. Oltre il limite la risposta è 400 con codice `model_too_long`, prima del router e dei contatori per target. La richiesta logica viene comunque registrata come `rejected` dal middleware della fase 2.

**Timeout per provider:** in config sono puntatori per distinguere assente da zero. In validazione si risolvono in un `Timeouts` completo per provider, salvato nel `Config` immutabile. Il proxy usa `cfg.TimeoutsFor(provider)`.

**Memoria:**

- `parseRequest` legge con un buffer di capacità `Content-Length` + 512 byte, se ammesso dal limite.
- `buildBody` riusa il risultato fra tentativi con stesso modello e stessa decisione su `include_usage`.
- Prima di `relay`, `req.fields` diventa nil e il corpo serializzato viene rilasciato (in origine: `res.Request` diventa nil, che non bastava; vedi la correzione sopra).
- Il README documenta `GOMEMLIMIT` e `GOGC` per il Pi, con i numeri misurati.

## Lasciato a chi implementa

- Se tentare l'approccio 2 della memoria, solo con un profilo che lo giustifichi e un confronto prima/dopo.

## Accettazione

- Quelle di P2, P3 e F7 negli obiettivi.
- Confronto prima/dopo registrato in `docs/misure/` con tracciamento attivo.
- Il criterio di uscita è il picco da 200 KiB ≤ 50 MiB **senza** `GOMEMLIMIT`, misurato prima e dopo questa fase. Se resta sopra, si registrano risultato e compromesso: la soglia non si cambia in silenzio.
- `deploy/gollmd.service` imposta già `GOMEMLIMIT=48MiB`. Il README spiega che quel valore è una protezione per il Pi e non serve a superare la prova.
- La misura sul Pi è un passo manuale, riportato nella stessa tabella.
