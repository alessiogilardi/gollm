# gollm · Obiettivi di prestazioni e funzionalità

**Stato** — Proposta di sviluppo basata sulla revisione di `5aaf3f0`. I nomi delle nuove opzioni e metriche sono proposte. Le soglie servono a valutare le modifiche e vanno confermate sul Raspberry Pi 3.

## 1. Risultato atteso

Un'applicazione indica un alias come `fast`. Chi gestisce il gateway può cambiare provider senza aggiornare il client. Se il primo provider è saturo e il secondo risponde, l'applicazione riceve una sola risposta e chi gestisce il servizio può ricostruire il percorso, il tempo perso e il consumo noto.

Questo scenario guida tre decisioni di progetto.

- **Contenere il costo per richiesta.** Il gateway deve inoltrare subito i dati, limitare la memoria durante i picchi e liberare risorse quando il client si disconnette.
- **Rendere prevedibile il routing.** Ogni alias deve avere un comportamento verificabile quando una destinazione è lenta, incompatibile o in cooldown.
- **Misurare il servizio ricevuto.** Gli esiti delle chiamate applicative e quelli dei tentativi verso i provider devono poter essere consultati separatamente.

Restano vincoli di progetto il singolo binario Go, la dashboard incorporata, YAML come unica dipendenza diretta e il funzionamento senza database, agenti o scritture su disco obbligatorie. Il contratto iniziale copre Chat Completions compatibile OpenAI, JSON e streaming SSE. Non si presume equivalenza qualitativa fra modelli.

## 2. Punto di partenza e budget proposti

Misure della revisione su macOS ARM64, Go 1.27.5, binario con CGO disabilitato e simboli rimossi. Una prova per scenario con provider locale simulato, 200 blocchi per stream a intervalli di 20 ms. Il benchmark campiona la memoria residente del solo gateway ogni 100 ms. Può perdere picchi più brevi.

| Indicatore | Riferimento osservato | Obiettivo iniziale |
|---|---:|---:|
| RSS a riposo | 12,5 MiB | ≤ 15 MiB |
| Picco RSS con 50 stream e prompt da 4 KiB | 25,9 MiB | ≤ 30 MiB |
| Picco RSS con 50 stream e prompt da 200 KiB | 56,8 MiB | ≤ 50 MiB |
| Binario macOS ARM64 | circa 7,4 MiB | ≤ 8 MiB a parità di build |
| Ritardo p95 aggiunto al primo byte, 4 KiB, 10 client locali | da misurare | ≤ 5 ms |
| Byte allocati per richiesta da 200 KiB | da misurare | riduzione ≥ 20% rispetto alla base |
| Throughput JSON a parità di carico e macchina | da misurare | regressione ≤ 5% |
| Richieste ammesse senza esito finale a prova conclusa | da misurare | 0 |

Il budget di 30 MiB riguarda il carico ordinario. La prova da 200 KiB misura il costo dei prompt grandi. Per superare entrambe le prove devono completarsi tutti e 50 gli stream contemporanei senza rifiuti, accodamenti artificiali o perdita di contenuto. Verificare anche la concorrenza effettiva presso il simulatore.

Le misure macOS non costituiscono una previsione per Linux ARM. Registrare separatamente i risultati per dispositivo, architettura e versione Go. Prima di fissare soglie di rilascio sul Pi, ripetere la misura sulla versione di partenza e su quella candidata.

## 3. Prestazioni

### P1 · Rendere confrontabili le misure

**Problema.** [memtest](../tools/memtest/main.go) misura la RSS durante lo streaming. Non separa il tempo del provider da quello del gateway e segnala gli stream incompleti nei log senza necessariamente fallire il processo.

**Interventi.** Conservare il test attuale e aggiungere benchmark Go per parsing, riscrittura del modello, estrazione di usage e registrazione concorrente delle metriche. Estendere il simulatore con modalità JSON, SSE, ritardo iniziale, interruzione e risposta 429. Fare terminare la prova con errore se il numero di risposte complete è diverso da quello atteso.

| Prova | Variabili | Misure |
|---|---|---|
| Percorso ordinario | JSON e SSE, 4 KiB, 1/10/50 client | richieste/s, p50, p95, p99, CPU, RSS |
| Prompt grandi | 200 KiB, 1/10/50 client | B/op, allocs/op, RSS, pause GC |
| Pressione sulla memoria | 1 MiB e limite configurato, concorrenza crescente sul Pi | richieste accettate e rifiutate, RSS, recupero |
| Failover | 429 immediato poi 200, timeout poi 200 | tempo totale, tentativi, primo byte |
| Monitoraggio | nessuna lettura e poi letture di stats e metriche ogni secondo | variazione di throughput e p95 |
| Stabilità | 30 minuti con cicli di carico e riposo | heap vivo dopo GC, goroutine, connessioni, errori |

Per misurare il ritardo aggiunto, alternare richieste dirette al simulatore e tramite gateway con payload equivalenti, connessioni calde e ritardi identici. Calcolare il p95 delle differenze per coppia e pubblicare anche le due distribuzioni. Misurare il primo byte del corpo separatamente dagli header. Il primo byte SSE può essere un commento, quindi non equivale necessariamente al primo token generato.

**Accettazione.** Ogni confronto riporta commit, macchina, sistema operativo, versione Go, parametri del runtime, numero di richieste, fallimenti e dispersione fra prove. Usare almeno cinque esecuzioni per scenario breve dopo il riscaldamento. Riportare mediana e intervallo dei picchi RSS. Per i percentili di latenza raccogliere almeno 1.000 richieste per scenario.

### P2 · Ridurre le allocazioni dei prompt

**Problema.** [parseRequest e buildBody](../internal/proxy/proxy.go) leggono il corpo, decodificano i campi in json.RawMessage e serializzano un nuovo oggetto a ogni tentativo. La copia della mappa duplica i riferimenti ai valori, mentre lettura, decodifica e serializzazione possono copiare il payload.

**Ordine degli esperimenti**

1. Profilare le allocazioni per richieste piccole e grandi, con uno e due tentativi. Individuare quanto resta vivo durante uno stream lungo.
2. Evitare ricostruzioni identiche fra tentativi quando modello e opzioni coincidono. Verificare che conservare il corpo serializzato non aumenti il picco di memoria.
3. Provare il riuso dei soli buffer piccoli a capacità limitata. Escludere dal riuso i buffer dei prompt grandi.
4. Valutare una riscrittura JSON più mirata solo se i profili mostrano ancora un costo dominante. Conservare validazione e semantica dei campi sconosciuti.

**Accettazione.** Raggiungere gli obiettivi della sezione 2 senza cambiare il contenuto semantico dei messaggi, dei tool o dei parametri aggiuntivi. Verificare caratteri Unicode, stringhe con escape, JSON annidato, opzioni streaming esplicite e failover fra provider con diverse impostazioni di usage. Scartare ottimizzazioni che migliorano la memoria a scapito del budget di throughput.

### P3 · Controllare la concorrenza

**Problema.** Il limite sul singolo corpo non limita la memoria complessiva. Cinquanta corpi da 10 MiB rappresentano fino a 500 MiB di dati in ingresso prima delle copie.

**Interventi.** Aggiungere un limite opzionale alle richieste attive prima della lettura del corpo. Iniziare senza coda. Quando i posti sono esauriti, rispondere con 503 e codice `gateway_busy`, senza contattare il provider. Distinguere la saturazione locale dai 429 ricevuti a monte. Limitare inoltre la lunghezza dei nomi modello prima di conservarli in metriche e cooldown.

**Accettazione.** Con limite N e N stream bloccati, la richiesta N+1 riceve subito 503. Una cancellazione rende disponibile un posto. Errori di parsing, timeout e interruzioni liberano sempre il posto. Health check e statistiche restano consultabili. Dimensionare N sul dispositivo reale, tenendo conto del limite del corpo. Un tetto alla concorrenza da solo non garantisce un tetto RSS.

### P4 · Evitare attese indefinite

**Problema.** In [proxy.send](../internal/proxy/proxy.go) il timer si ferma all'arrivo degli header. Il provider può inviare 200 e poi restare silenzioso. Anche la lettura parziale dei corpi di errore ha un limite in byte ma nessun limite temporale dedicato.

| Fase | Comportamento proposto | Prova di accettazione |
|---|---|---|
| Attesa header | mantenere i timeout esistenti e gestire la scadenza concorrente con la risposta | nessun panic quando risposta e timer coincidono |
| Attesa del primo dato | timeout configurabile dopo gli header. In SSE termina al primo evento `data:`, non con i commenti | 200 seguito da silenzio, corpo vuoto o soli commenti SSE consente il fallback se previsto |
| Stream attivo | timeout di inattività rinnovato sui dati | uno stream regolare supera molte volte la durata del timeout |
| Stream già inoltrato | interrompere la risposta e registrare la causa | nessun secondo provider dopo l'inizio della risposta |
| Corpo di errore | abbandonare rapidamente la lettura se il provider si blocca | un 429 senza corpo concluso non blocca il fallback |
| Client disconnesso | annullare il lavoro a monte | esito di cancellazione, nessun cooldown causato dal client |

I commenti SSE ricevuti prima del primo evento `data:` vanno trattenuti, con un limite in byte, e inoltrati insieme a esso. Inviarli subito renderebbe impossibile il fallback. Superato il limite, il tentativo fallisce come per la scadenza del timeout.

Distinguere il timer di lettura upstream da una scrittura bloccata verso un client lento. Usare test con tempi controllati. Verificare che il numero di timer e goroutine ritorni stabile dopo cicli ripetuti. Il failover prima del primo dato può comunque comportare lavoro già eseguito e fatturato dal primo provider.

## 4. Funzionalità

### F1 · Collegare richieste e tentativi

Una richiesta logica inizia all'ingresso di `POST /v1/chat/completions`, prima del controllo della chiave del gateway. Un tentativo inizia quando il gateway prova una destinazione. Una richiesta rifiutata localmente può avere zero tentativi. Una richiesta con failover ne ha più di uno.

| Livello | Informazioni minime |
|---|---|
| Richiesta | ID gateway, istante, alias, client se noto, streaming, durata totale, tempo al primo byte, esito, stato HTTP se inviato, numero di tentativi |
| Tentativo | ID gateway, progressivo, provider, modello, durata, stato upstream se disponibile, causa di errore, consumo noto |
| Aggregati | richieste attive e concluse, esiti, richieste con failover, tentativi, 429, token e copertura |

Generare un ID proprio e restituirlo in `X-Request-ID`, anche negli errori quando possibile. Oggi quell'header riporta al client l'ID del provider: è un cambio di comportamento da dichiarare nel README. Inoltrare l'eventuale ID upstream in `X-Upstream-Request-ID` e conservarlo nel dettaglio del tentativo. Non registrare prompt, risposte, credenziali o header arbitrari. Usare classi di errore stabili per gli aggregati.

**Regole di conteggio**

- Registrare un solo esito finale per richiesta. Separare successo, rifiuto locale, errore upstream, timeout, cancellazione e stream interrotto. Un HTTP 200 già inviato può accompagnare uno stream interrotto.
- Contare una richiesta con failover quando parte il secondo tentativo. Saltare un target in cooldown prima del primo tentativo non costituisce failover.
- Misurare la durata totale dall'ingresso alla fine dell'inoltro, compresi tutti i tentativi. Se non parte alcun byte, lasciare il tempo al primo byte assente.
- Conservare la semantica esistente di `gollm_requests_total` per chi la usa già. Aggiungere `gollm_client_requests_total`, `gollm_failovers_total` e `gollm_inflight_requests`. Etichettare chiaramente i tentativi nella dashboard.
- Tenere gli ID nel dettaglio recente, mai nelle label Prometheus. Usare solo alias e client configurati come dimensioni, raggruppando valori sconosciuti. Limitare il numero di record e segnalare eventuali dettagli già espulsi dal buffer.

**Caso guida.** Un 429 seguito da 200 produce una richiesta riuscita, due tentativi, un errore upstream e un failover. La dashboard deve mostrare entrambi i tentativi sotto lo stesso ID. Una richiesta con modello sconosciuto o con chiave del gateway errata produce un rifiuto locale e zero tentativi. Nel secondo caso il corpo non viene letto e l'alias resta assente.

### F2 · Misurare l'affidabilità dei consumi

[usage.go](../internal/proxy/usage.go) cerca usage nella coda della risposta. L'approccio limita la memoria ma non garantisce la presenza dei dati. Conservare il limite e rendere esplicita l'incertezza.

- Distinguere valori comunicati, parziali e assenti. Uno zero esplicito è un dato valido. Un oggetto vuoto non prova che il consumo sia zero.
- Sommare solo quantità note, una volta per tentativo. Per la richiesta indicare se il totale è parziale. Non sommare nuovamente i totali delle richieste negli aggregati per provider.
- Mostrare la copertura come risposte upstream 2xx completate con entrambi i conteggi disponibili divise per tutte le risposte upstream 2xx completate. Separare JSON e SSE. Se il denominatore è zero mostrare “n.d.”.
- Rispettare le opzioni streaming inviate dal client. Abilitare la richiesta automatica di usage solo sui provider configurati per supportarla.

**Accettazione.** Provare JSON e SSE con usage valido, nullo, incompleto, esplicitamente zero, diviso fra letture, assente o fuori dalla finestra conservata. Nessun caso sconosciuto deve apparire come consumo nullo accertato. Il corpo inoltrato rimane invariato.

### F3 · Rendere prevedibile il cambio di provider

Il client deve poter continuare a usare lo stesso alias dopo un reload. Conservare l'inoltro dei campi sconosciuti e del modello effettivo nella risposta. Riscrivere ogni evento SSE aumenterebbe il lavoro sul percorso più frequente.

| Caso | Decisione proposta |
|---|---|
| Alias vincolato a un solo target | rispettare la scelta esplicita |
| Tutti i target in cooldown | mantenere il comportamento corrente di default e aggiungere una modalità che evita nuovi tentativi |
| Tutti i target limitati per quota in modalità di attesa | 429 con Retry-After basato sulla prima scadenza utile |
| Indisponibilità mista in modalità di attesa | 503 con indicazione temporale se nota |
| Richiesta con immagini o tool | filtrare solo incompatibilità dichiarate esplicitamente nella configurazione |
| Nessun target compatibile | errore locale comprensibile, zero chiamate upstream |
| 400 generico | nessun retry automatico indiscriminato |
| Accesso diretto provider/modello | consentire di disabilitarlo per installazioni che espongono solo alias |

Introdurre le capacità dichiarative dopo i test di compatibilità. Una capacità non dichiarata rimane sconosciuta. Non mantenere un catalogo automatico dei modelli. Per gli errori generati dal gateway restituire un codice stabile e l'ID richiesta. Quando falliscono tutte le destinazioni, conservare nel messaggio l'elenco dei tentativi (provider, modello e causa) documentato nel README, senza riportare i corpi di errore dei provider.

**Accettazione.** Cambiare provider via reload durante uno stream. La chiamata in corso termina sulla configurazione precedente e quella successiva usa la nuova. Verificare che un reload invalido mantenga il servizio attivo e che le configurazioni esistenti continuino a funzionare.

### F4 · Rendere leggibili i dati

Evolvere la [dashboard incorporata](../internal/server/web/index.html) e `/stats` insieme, conservando i campi già esposti.

1. **Servizio** — richieste attive, concluse per esito, failover, p95 totale, primo byte e copertura token. Indicare periodo, finestra dei campioni e uptime.
2. **Provider** — tentativi, errori, 429, latenza e cooldown effettivo. Allineare il valore mostrato alla scadenza mantenuta dal router anche quando arrivano cooldown sovrapposti.
3. **Richieste recenti** — alias, esito, durata, consumo e dettaglio espandibile dei tentativi. Rendere distinguibile uno stream troncato dopo HTTP 200.
4. **Applicazioni** — opzionalmente associare chiavi configurate a nomi client stabili. Conservare la modalità a chiave singola. Mostrare solo nomi e aggregati.

**Accettazione.** Il caso guida di F1 è ricostruibile dalla dashboard senza consultare i log. Con il registro pieno e letture concorrenti di stats e metriche, verificare il budget di throughput di P1. Se emerge contesa, copiare sotto lock soltanto i dati necessari e calcolare ordinamenti e percentili fuori dal lock.

### F5 · Storico e costi facoltativi

Dare priorità alla qualità dei dati prima di persisterli. Aggiungere in ordine indipendente, con funzionalità disattivate per impostazione predefinita.

- **Snapshot dei contatori.** Formato versionato, scrittura su file temporaneo e sostituzione atomica. Non ripristinare richieste attive o timer. Evidenziare il periodo effettivamente coperto dai dati.
- **Eventi JSONL.** Coda limitata, scritture in background, rotazione e limite di spazio. Se la coda è piena, contare gli eventi persi e mantenere operativo il gateway.
- **Costo stimato.** Tariffe manuali per provider e modello, valuta e unità esplicite. Conservare la tariffa applicata all'evento. Mostrare stime parziali se mancano prezzi o token. Non presentare il risultato come fattura.

**Accettazione.** A funzionalità spente non si creano file. Con disco pieno, snapshot corrotto o writer lento il gateway continua a inoltrare richieste e segnala il problema. Un riavvio non duplica i consumi. Un provider senza tariffa non appare gratuito.

### F6 · Riconoscere gli errori dentro lo stream

**Problema.** Alcuni provider, come OpenRouter, segnalano un errore a stream già aperto con un evento che contiene un oggetto `error`, dopo aver inviato HTTP 200. Oggi [relay](../internal/proxy/proxy.go) registra il tentativo come riuscito.

**Interventi.** Cercare un oggetto `error` di primo livello nella coda già conservata per usage, con la stessa tecnica di [usage.go](../internal/proxy/usage.go): nessuna analisi del contenuto e nessuna memoria aggiuntiva. Registrare l'esito come stream interrotto con causa `upstream_stream_error`. Il corpo inoltrato al client resta invariato e non scatta failover, perché la risposta è già iniziata. Applicare il cooldown di errore come per uno stream interrotto.

**Accettazione.** Un evento di errore nell'ultimo blocco produce un tentativo fallito. Un testo generato che contiene la parola `"error"` fra virgolette non viene scambiato per un errore. Un errore uscito dalla finestra conservata resta non rilevato: documentare il limite.

### F7 · Timeout per provider

**Problema.** I timeout sono globali. Un provider rapido e uno lento condividono la stessa attesa, che va tarata sul più lento.

**Interventi.** Consentire in `providers.*.timeouts` gli stessi campi della sezione globale, compresi quelli introdotti da P4. Un campo assente eredita il valore globale. Validare i valori come quelli globali.

**Accettazione.** Due provider con timeout diversi scadono ciascuno al proprio valore nello stesso alias con failover. Una config senza override si comporta come oggi. Un reload applica i nuovi valori alle sole richieste successive.

### F8 · Header aggiuntivi per provider (opzionale)

**Problema.** Alcuni provider usano header facoltativi per identificare l'applicazione, per esempio `HTTP-Referer` e `X-Title` su OpenRouter. Oggi non si possono inviare.

**Interventi.** Aggiungere `providers.*.headers` con valori statici. Rifiutare in validazione `Authorization`, `Content-Type`, `Host` e gli header hop-by-hop: le credenziali restano solo in `api_key_env`. Non mostrare i valori in log, `/stats` o `/metrics`.

**Accettazione.** Gli header configurati arrivano al provider indicato e a nessun altro. Una config con un header vietato non parte e un reload con lo stesso errore mantiene la config precedente.

### F9 · Proteggere gli endpoint di monitoraggio

**Problema.** `/stats`, `/metrics` e la dashboard sono aperti anche quando il gateway ascolta in rete. Mostrano provider, modelli e conteggi.

**Interventi.** Aggiungere `server.protect_monitoring`, falso per impostazione predefinita. Se vero, `/stats` e `/metrics` richiedono la chiave del gateway come `/v1/*`. La pagina `/` resta pubblica perché contiene solo il codice della dashboard, senza dati. Il browser non invia header `Authorization` aprendo una pagina, quindi la dashboard chiede la chiave all'utente, la conserva solo nella sessione del browser e la invia come Bearer nelle sue richieste a `/stats`. `/healthz` resta sempre libero per systemd e per i controlli dei sottoprocessi.

**Accettazione.** Con l'opzione attiva e senza chiave, `/stats` e `/metrics` rispondono 401 e `/` non mostra dati. Con la chiave corretta la dashboard funziona come oggi. L'opzione attiva senza `server.api_key_env` è un errore di configurazione.

### F10 · Log per richiesta

**Problema.** Su stderr finiscono solo i tentativi falliti. Senza dashboard aperta non si ricostruisce che cosa è successo a una richiesta.

**Interventi.** Aggiungere il flag `--access-log`, spento di default. Scrive una riga strutturata per richiesta logica con ID, alias, client se noto, esito, stato, durata, tempo al primo byte e tentativi con provider, modello e causa. Riusare il record di F1: nessun prompt, nessuna risposta, nessun header arbitrario.

**Accettazione.** Il caso guida di F1 produce una sola riga con due tentativi. Con il flag spento non si scrive nulla in più. Il throughput resta nel budget di P1 con il flag attivo.

### F11 · Prontezza del servizio (opzionale)

**Problema.** `/healthz` indica solo che il processo risponde. Non dice se gli alias possono essere serviti.

**Interventi.** Aggiungere `GET /readyz`: 200 se ogni alias ha almeno una destinazione con chiave presente e fuori cooldown, altrimenti 503 con l'elenco degli alias non serviti. Non contattare i provider: la risposta deriva solo da config, ambiente e stato del router. Lasciare invariato `/healthz` e il contratto del sottoprocesso.

**Accettazione.** Un alias le cui destinazioni sono tutte senza chiave o in cooldown rende `/readyz` 503. Un alias con una destinazione senza chiave e un'altra utilizzabile resta pronto. Allo scadere del cooldown torna 200 senza nuove richieste. La risposta non contiene chiavi.

## 5. Infrastruttura

### I1 · Integrazione continua e rilasci

**Problema.** Il repository non ha CI né tag. La versione deriva da `git describe` e i binari per il Pi si producono solo a mano con `make dist`.

**Interventi.** Aggiungere una GitHub Action che esegue `make check` e `make dist` su ogni push e pull request. Aggiungere un flusso di rilascio come nei progetti Python dell'utente: a ogni push su `main`, dopo la CI, la versione si calcola dai gitmoji dall'ultimo tag. Se un commit la richiede, si crea il tag `v*` e si pubblicano i binari di `make dist` con i checksum SHA-256. Nessuna nuova dipendenza nel modulo Go.

**Accettazione.** Una pull request con un test rotto risulta fallita. Un rilascio produce una release con un binario per ogni piattaforma di `make dist` e la versione corretta nella riga `ready`.

## 6. Sequenza di consegna

| Fase | Contenuto | Criterio di uscita |
|---|---|---|
| 0 · Rete di sicurezza | I1 | CI verde su `main`, primo rilascio con binari |
| 1 · Misure e stabilità | P1, P4, F6 | baseline riproducibile, timeout verificati, stream lunghi integri |
| 2 · Tracciamento minimo | F1, F2, F10, prima vista di F4 | caso 429 → 200 ricostruibile, cancellazioni distinte, copertura token visibile |
| 3 · Memoria e carico | P2, P3, F7 | confronto prima/dopo con tracciamento attivo, limiti e recupero verificati sul Pi |
| 4 · Routing e operatività | F3, F9, completamento F4, opzionali F8 e F11 | cambio provider senza modifiche al client, metriche coerenti con il router |
| 5 · Estensioni opzionali | F5 | persistenza e costi isolati dal percorso di inoltro |

Ripetere le prove ordinarie dopo ogni fase. Se un obiettivo non viene raggiunto, registrare il risultato e il compromesso prima di cambiare soglia. Una riduzione di RSS ottenuta rifiutando parte del carico non vale come ottimizzazione.

## 7. Come ripetere le verifiche

Dalla radice del progetto, su una macchina che consenta connessioni loopback e disponga di Go, make e ps.

```sh
git rev-parse --short HEAD
go version
go env GOOS GOARCH
make check
make build
go build -o dist/memtest ./tools/memtest
go build -o dist/loadtest ./tools/loadtest
./dist/memtest -bin ./dist/gollmd -streams 50 -prompt 4096 -chunks 200
./dist/memtest -bin ./dist/gollmd -streams 50 -prompt 204800 -chunks 200
./dist/loadtest -bin ./dist/gollmd -label "$(git rev-parse --short HEAD)" -mode sse -clients 10 -requests 1000
```

Questi comandi coprono i test, la misura RSS e la latenza: `memtest` e `loadtest` escono con codice 1 se una risposta è incompleta. I valori di partenza della fase 1 sono in [misure/baseline.md](misure/baseline.md). Le misure delle allocazioni si eseguono senza race detector.

```sh
go test -run '^$' -bench . -benchmem -count 5 ./internal/proxy ./internal/metrics
```

Per ogni modifica conservare una riga di confronto per scenario.

| Commit e macchina | Scenario | Completate / avviate | RSS picco | B/op | p95 primo byte | p95 totale | Richieste/s | Note |
|---|---|---|---|---|---|---|---|---|
| da compilare | — | — | — | — | — | — | — | — |

I test locali verificano il comportamento del gateway. La compatibilità con un provider reale richiede prove separate e autorizzate per ciascuna combinazione di endpoint, modello e funzionalità utilizzata.
