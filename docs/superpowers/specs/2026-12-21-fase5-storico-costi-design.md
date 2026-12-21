# Fase 5 · Storico e costi (F5)

**Obiettivo di riferimento:** F5 in [obiettivi](../../obiettivi.md). **Stato:** approvato dall'utente ("vai con tutto"); le scelte marcate *[scelta di Claude]* sono da verificare in lettura.

## Perché

I contatori si azzerano a ogni riavvio, e chi usa provider a pagamento vuole una stima di spesa. Sul Pi la scheda SD si consuma con le scritture, quindi tutto è spento di default e le scritture sono rare.

## Obiettivi

Tre funzioni indipendenti, nell'ordine in cui vanno consegnate:

1. snapshot dei contatori;
2. eventi JSONL;
3. costo stimato.

## Non obiettivi

- Database.
- Interrogazioni sullo storico dalla dashboard.
- Fatturazione.

## Anti-obiettivi

- Un file creato a funzione spenta.
- Una richiesta rallentata o rifiutata da un disco lento o pieno.
- Un provider senza tariffa mostrato come gratuito.

## Approcci considerati

Per lo snapshot:

1. **Un file JSON versionato riscritto ogni N minuti con file temporaneo e `rename` (scelto).** Scrittura atomica e un solo file, con frequenza decisa da chi installa.
2. **Append di delta.** Meno byte per scrittura, ma serve compattazione e il ripristino è più fragile.

Per gli eventi:

1. **Coda limitata e una goroutine di scrittura, rotazione per dimensione (scelto).** Il percorso di inoltro non aspetta mai il disco.
2. **Scrittura sincrona con buffer:** un disco lento rallenterebbe le risposte.

## Decisioni

**Configurazione** (nuova sezione `storage`):

| Campo | Default | Significato |
|---|---|---|
| `storage.snapshot_path` | vuoto (spento) | File dello snapshot |
| `storage.snapshot_interval` | `10m` | Frequenza, minimo `1m` |
| `storage.events_path` | vuoto (spento) | File JSONL corrente |
| `storage.events_max_bytes` | `10 MiB` | Dimensione oltre la quale si ruota |
| `storage.events_keep` | `3` | File ruotati conservati |
| `storage.events_queue` | `1024` | Eventi in coda prima di perderli |
| `prices` | assente | Tariffe manuali, vedi sotto |

Il percorso dello snapshot e quello degli eventi si cambiano solo al riavvio; un reload che li modifica tiene i vecchi e lo segnala nei log *[scelta di Claude: evita di gestire due writer]*.

**Snapshot:**

- Formato `{"version":1,"saved_at":...,"since":...,"targets":[...],"service":{...}}`.
- Si scrive anche alla chiusura con `SIGTERM`.
- All'avvio i contatori ripartono dai valori salvati. Richieste attive, cooldown e campioni di latenza non si ripristinano.
- `/stats` aggiunge `since`, l'inizio del periodo coperto dai contatori.
- Uno snapshot corrotto o di versione sconosciuta viene ignorato, con un avviso nei log, e rinominato `.bad`: il gateway parte comunque.
- Nessuna duplicazione: un riavvio carica i valori salvati senza ri-sommarli.

**Eventi:** una riga per richiesta logica, con lo stesso contenuto della riga `--access-log` della fase 2 più i consumi. La rotazione rinomina `events.jsonl` in `events.jsonl.1` e fa scorrere i più vecchi. Gli eventi persi per coda piena o errore di scrittura sono contati in `gollm_events_dropped_total` e in `/stats`.

**Costi:**

- Formato:
  ```yaml
  prices:
    currency: EUR
    unit_tokens: 1000000
    models:
      groq/openai/gpt-oss-20b: {prompt: 0.10, completion: 0.50}
  ```
  La chiave è `provider/modello`.
- Ogni tentativo riuscito registra la tariffa applicata.
- Il costo si calcola solo con i token `reported`. Una richiesta con token parziali o senza tariffa ha costo `partial`, e i totali dicono quante richieste sono escluse.
- `/stats` e la dashboard mostrano "stima", mai "fattura".
- La valuta è unica: niente conversioni.

**Chiusura** *[scelta di Claude]*:

- Su `SIGTERM` il gateway prima smette di accettare richieste e attende quelle in corso, come oggi, entro i 30 secondi del contratto.
- Poi ha al massimo 3 secondi per l'ultimo snapshot e per svuotare la coda degli eventi.
- Gli eventi non scritti entro quel limite si perdono e vengono contati nell'ultimo snapshot.
- Gli aggiornamenti dei contatori successivi all'ultimo snapshot periodico si perdono solo in caso di arresto non pulito.

**Installazione con systemd:**

- `deploy/gollmd.service` aggiunge `StateDirectory=gollmd`, compatibile con `DynamicUser=yes` e `ProtectSystem=strict`.
- Il README indica `/var/lib/gollmd/` come percorso per snapshot ed eventi.

**Costi nello snapshot:**

- Lo snapshot salva per target i token e il costo già accumulato con la sua valuta. I costi passati non si ricalcolano mai con le tariffe correnti.
- Se al caricamento o al reload `currency` o `unit_tokens` cambiano, i costi accumulati restano nella vecchia valuta, sotto `previous_cost` in `/stats`, e i nuovi ripartono da zero. I token non cambiano.
- Senza eventi JSONL la tariffa applicata a ogni tentativo si vede solo nelle richieste recenti in memoria.

**Errori del disco:**

- Ogni errore di scrittura incrementa `gollm_storage_errors_total{kind}` e produce al massimo un avviso al minuto per tipo.
- `/readyz` non cambia.

## Lasciato a chi implementa

- Il nome dei file temporanei, purché stiano nella stessa directory del file finale, così il `rename` resta atomico.

## Accettazione

- Quelle di F5 negli obiettivi.
- Con `storage` assente non si crea alcun file, verificato in un test con directory vuota.
- Un writer bloccato non cambia la latenza delle richieste: test con un writer finto che non ritorna.
