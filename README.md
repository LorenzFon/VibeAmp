# VibeAmp

VibeAmp stellt Mistral Vibe als MCP-Server in Amp bereit. Der Server ist in Go
geschrieben, läuft als Docker-Container und gibt Coding-, Refactoring- und
Analyse-Aufgaben an die Vibe-CLI weiter. Die Aufrufe laufen über die Vibe-CLI
und damit über das Vibe-Code-Kontingent deines Mistral-Plans.

```
Amp ──MCP (stdio oder HTTP)──> vibe-mcp ──exec──> vibe … --output json -p   (Prompt über stdin)
                                   │                        │
                                   │                        └──> Mistral API (Vibe-Kontingent)
                                   └──> usage.jsonl (Runs, Tokens, Kosten)
```

## Tools

| Tool | Zweck |
| --- | --- |
| `vibe_delegate` | Delegiert eine Aufgabe. `task` wählt `code`, `refactor` oder `analyze`. Optional: `paths`, `workdir`, `model`, `thinking`, `max_turns`, `time_limit_seconds`, `session_id`. |
| `vibe_usage` | Zeigt Vibe-Version, Authentifizierung, Workspace und den Verbrauch dieses Bridges: heute, letzte 7 Tage, gesamt. |

`code` und `refactor` ändern Dateien im eingebundenen Repository und dürfen
Shell-Befehle ausführen. `analyze` ist lesend: Vibe bekommt keine Editier- und
keine Shell-Tools (`edit`, `write_file`, `bash` sind deaktiviert), lädt keine
Projektkonfiguration aus `.vibe/` und liefert Fundstellen mit Datei- und
Zeilenbezug. Eine repoweite Suche gibt es dabei nicht: Übergib die zu
untersuchenden `paths`, Verzeichnisse werden als Dateiliste in den Prompt
aufgenommen.

Jeder Lauf liefert Antwort, Session-ID, Tokens, Kosten und die Dateien, die der
Lauf im Working Tree geändert, neu angelegt oder gelöscht hat. Pfade im Ergebnis
sind relativ zum übergebenen `workdir`. Ohne Git-Workspace entfällt die
Dateiliste und der Lauf vermerkt das als Warnung. Mit `session_id` setzt du eine
Delegation fort.
Der Tool-Aufruf blockiert, bis Vibe fertig ist; `time_limit_seconds` begrenzt
die Laufzeit (Default 900, Maximum 3600). Wird der Aufruf abgebrochen, beendet
der Bridge Vibe per SIGTERM, sodass Export und Session-ID erhalten bleiben und
du mit `session_id` fortsetzen kannst.

## Kontingent

Der Container ruft `vibe` auf, nicht die Chat-API direkt. Für jede Delegation
startet er exakt den Headless-Modus `vibe -p`; der Prompt kommt über stdin, wie
in der Vibe-Doku beschrieben. Das hält ihn aus der Prozessliste heraus und
umgeht Argument-Limits sowie Flag-Verwechslungen. Es gibt keinen direkten API-Pfad. Deshalb zählen die Läufe gegen das Vibe-Code-Kontingent
deines Plans (Free, Pro, Team oder Enterprise). Der API-Key aus [Code › Vibe CLI](https://chat.mistral.ai/code/extensions)
funktioniert für alle diese Pläne.

Vibe hat keinen Headless-Endpunkt für das Restkontingent. Den aktuellen Stand
zeigt das Mistral-Konsolen-Gauge; `vibe_usage` zählt nur, was dieser Bridge
selbst verbraucht hat, und speichert das in `usage.jsonl` unter `VIBE_STATE_DIR`.

## Schnellstart

1. Key unter [Code › Vibe CLI](https://chat.mistral.ai/code/extensions) erzeugen.
2. `.env` anlegen und den Key eintragen:

   ```bash
   cp env.example .env
   ```

3. Image bauen:

   ```bash
   docker build -t vibe-mcp .
   ```

4. In Amp registrieren. Der Container spricht standardmäßig MCP über stdio:

   ```bash
   amp mcp add vibe -- docker run --rm -i --init \
     --env-file /absoluter/pfad/zu/.env \
     -v /absoluter/pfad/zum/repo:/workspace \
     -v vibe-home:/data/vibe \
     vibe-mcp
   ```

   Alternativ in `~/.config/amp/settings.json`:

   ```json
   {
     "amp.mcpServers": {
       "vibe": {
         "command": "docker",
         "args": [
           "run", "--rm", "-i", "--init",
           "--env-file", "/absoluter/pfad/zu/.env",
           "-v", "/absoluter/pfad/zum/repo:/workspace",
           "-v", "vibe-home:/data/vibe",
           "vibe-mcp"
         ]
       }
     }
   }
   ```

   Das Named Volume `vibe-home` hält Vibe-Sessions und vertraute Ordner über
   Container-Neustarts hinweg.

5. Im Thread delegieren, zum Beispiel:

   > Analysiere `internal/server` mit Vibe und nenne die drei riskantesten Stellen.

   > Lass Vibe den Parser in `internal/parser` refaktorieren und danach die Tests laufen.

Unter Linux läuft der Container als UID 1000. Hat dein Benutzer eine andere UID,
starte ihn mit deinen IDs und einem State-Verzeichnis, das dir gehört:

```bash
mkdir -p ~/.vibe-mcp
docker run --rm -i --init --user "$(id -u):$(id -g)" -e HOME=/tmp \
  --env-file /absoluter/pfad/zu/.env \
  -v /absoluter/pfad/zum/repo:/workspace \
  -v "$HOME/.vibe-mcp:/data/vibe" \
  vibe-mcp
```

## HTTP-Modus lokal

Für andere Clients im selben Rechner kann der Container Streamable HTTP
sprechen. Der Server startet im HTTP-Modus nur mit gesetztem Token:

```bash
cp env.example .env          # MISTRAL_API_KEY und VIBE_MCP_TOKEN eintragen
mkdir -p workspace           # Repos, die Vibe bearbeiten darf
docker compose up --build
```

- MCP-Endpunkt: `http://localhost:8765/mcp`
- Health: `http://localhost:8765/healthz`
- Der Port ist in `compose.yaml` nur an `127.0.0.1` gebunden.
- Jeder Aufruf braucht `Authorization: Bearer <VIBE_MCP_TOKEN>`; das Token muss
  mindestens 32 Zeichen haben.

Ohne `VIBE_MCP_TOKEN` bricht der Container mit einer Fehlermeldung ab, statt
einen Code ausführenden Dienst ungeschützt zu starten.

## Produktion mit HTTPS

`compose.prod.yaml` startet den Bridge zusammen mit Caddy. Caddy holt und
erneuert das TLS-Zertifikat für `VIBE_DOMAIN`, leitet HTTP auf HTTPS um und
reicht `/mcp` und `/healthz` an den internen Container weiter. Der Bridge selbst
veröffentlicht keinen Port.

Voraussetzungen:

- Ein A/AAAA-Record von `VIBE_DOMAIN` zeigt auf den VPS oder Homeserver.
- Port 80 und 443 (TCP, optional 443/UDP für HTTP/3) sind offen beziehungsweise
  am Router weitergeleitet.
- Ein eigenes Verzeichnis für die Repos, die Vibe bearbeiten darf. Lege dort
  keine Secrets ab; Vibe kann alles darin lesen:

  ```bash
  mkdir -p workspace
  git clone git@github.com:du/projekt.git workspace/projekt
  # Der Container läuft als UID 1000. Wenn du als root klonst:
  chown -R 1000:1000 workspace
  ```

  Das gilt auch für `docker compose` mit einer anderen Host-UID: das Verzeichnis
  muss für UID 1000 beschreibbar sein.

`.env` für den Produktionsbetrieb:

```bash
# Token erzeugen: openssl rand -hex 32
MISTRAL_API_KEY=...
VIBE_MCP_TOKEN=...
VIBE_DOMAIN=vibe.example.com
VIBE_WORKSPACE_PATH=./workspace
```

Start und Prüfung:

```bash
docker compose -f compose.prod.yaml up -d --build
curl https://vibe.example.com/healthz   # ok
```

In Amp als Remote-Server registrieren:

```bash
set -a; . ./.env; set +a
umask 077
printf '%s' "$VIBE_MCP_TOKEN" > ~/.config/amp/vibe-token
amp mcp remote --personal add Vibe https://vibe.example.com/mcp \
  --auth bearer --bearer-token-file ~/.config/amp/vibe-token
```

Aktualisieren, ohne Sessions und Zertifikate zu verlieren:

```bash
git pull
docker compose -f compose.prod.yaml up -d --build
```

`vibe-home`, `caddy-data` und `caddy-config` sind Named Volumes. `docker compose
down` ohne `-v` behält sie.

Hinweis: Cloudflare-Proxy und -Tunnel brechen Antworten nach rund 100 s ab (nicht
geprüft). Lange `code`-Läufe sollten Caddy direkt erreichen oder per `session_id`
fortgesetzt werden.

Ohne eigene öffentliche IP: Cloudflare Tunnel oder Tailscale Funnel vor den
Bridge setzen und ihn nur auf `127.0.0.1` lauschen lassen; dann entfällt Caddy.
Betreibt bereits ein Reverse Proxy TLS, veröffentliche stattdessen
`127.0.0.1:8765:8765` und leite den Proxy auf diesen Port.

## Sicherheit

- `code` und `refactor` laufen mit `--auto-approve` und `--trust`. Vibe darf
  damit im Container beliebige Shell-Befehle ausführen, das eingebundene
  Repository schreiben und dessen `.vibe/`-Konfiguration samt MCP-Servern laden.
  Binde nur Repositories ein, denen du das erlaubst, und nie dein
  Home-Verzeichnis.
- `analyze` bekommt keine Schreib- und Shell-Tools und läuft ohne `--trust`.
  Eine `.vibe/config.toml` im Repo wird deshalb nicht geladen und kann keine
  MCP-Server starten.
- Die Prompts verbieten Commits, Pushes und History-Rewrites. Der Container hat
  außerdem keine Git-Zugangsdaten, kann also nicht pushen.
- `VIBE_READ_ONLY=true` verbietet `code` und `refactor` komplett. Dann sind nur
  Analyse-Läufe möglich.
- Der API-Key wird als Umgebungsvariable durchgereicht und nie geloggt.
- Im HTTP-Modus ist `VIBE_MCP_TOKEN` Pflicht und muss mindestens 32 Zeichen
  haben. Der Vergleich läuft in konstanter Zeit, `401` trägt
  `WWW-Authenticate`, und Requests sind auf 8 MiB sowie kurze Header-Timeouts
  begrenzt. Das Token ist die einzige Authentifizierung; behandle es wie ein
  Passwort und rotiere es bei Verdacht.
- `compose.prod.yaml` veröffentlicht nur Caddy auf 80/443. Der Bridge läuft ohne
  Portfreigabe im internen Netz, ohne Linux-Capabilities und mit
  `no-new-privileges`.
- Ein öffentlich erreichbarer Endpunkt führt Code im eingebundenen Workspace
  aus. Binde nur Repos ein, denen du das erlaubst, und halte Zugangsdaten aus
  diesem Verzeichnis heraus. Rate-Limits oder WAF-Regeln müssen davor, zum
  Beispiel im Reverse Proxy oder bei Cloudflare.
- Für einen öffentlich erreichbaren, rein lesenden Dienst setze zusätzlich
  `VIBE_READ_ONLY=true`. Dann sind nur `analyze`-Läufe möglich.
- Das Bearer-Token wird dem Vibe-Prozess nicht als Umgebungsvariable
  mitgegeben. Das ist nur Hygiene, kein Schutz: Ein `code`-Lauf läuft unter
  derselben UID und kann `/proc/<pid>/environ` des Bridges sowie
  `MISTRAL_API_KEY` lesen. Die Container-Grenze schützt
  nicht vor einem bösartigen Repo oder Prompt. Exponiere `code`/`refactor`
  öffentlich nur mit einem vertrauenswürdigen Workspace und am besten mit
  eingeschränktem Netzwerk-Egress.

## Konfiguration

| Variable | Default | Bedeutung |
| --- | --- | --- |
| `MISTRAL_API_KEY` | – | Key aus Code › Vibe CLI. Nötig für echte Läufe. |
| `VIBE_WORKSPACE` | Arbeitsverzeichnis, im Image `/workspace` | Wurzel, in der Aufträge laufen dürfen. |
| `VIBE_HOME` | `~/.vibe`, im Image `/data/vibe` | Vibe-Konfiguration, Sessions, Credentials. |
| `VIBE_STATE_DIR` | `VIBE_HOME` | Ablage für `usage.jsonl` und temporäre Läufe. |
| `VIBE_MODEL` | Vibe-Standard | Standard-Modellalias, z. B. `mistral-medium-3.5`. |
| `VIBE_READ_ONLY` | `false` | Verbietet schreibende Tasks. |
| `VIBE_MAX_CONCURRENT` | `2` | Parallele Läufe (1–16); `code`/`refactor` höchstens einer. |
| `VIBE_MAX_TURNS` | `12` | Standard-Turn-Limit (1–60). |
| `VIBE_TIME_LIMIT` | `900` | Standard-Zeitlimit in Sekunden (30–3600). |
| `VIBE_MCP_HTTP` | leer | Listen-Adresse für HTTP, z. B. `:8765`. Leer bedeutet stdio. |
| `VIBE_MCP_TOKEN` | – | Pflicht im HTTP-Modus, mindestens 32 Zeichen. Bearer-Token für alle `/mcp`-Aufrufe. |
| `VIBE_DOMAIN` | – | Domain für `compose.prod.yaml`; Caddy holt dafür das TLS-Zertifikat. |
| `VIBE_WORKSPACE_PATH` | `./workspace` | Host-Verzeichnis, das die Compose-Dateien nach `/workspace` mounten. |

Die Vibe-CLI lässt sich beim Image-Build pinnen:

```bash
docker build --build-arg MISTRAL_VIBE_VERSION=3.2.1 -t vibe-mcp .
```

## Entwicklung

```bash
make build        # bin/vibe-mcp
make test         # Unit-Tests + Integrationstest gegen die echte Vibe-CLI
make test-short   # ohne CLI-Integrationstest
make http         # lokaler HTTP-Server auf :8765
```

Der Integrationstest startet einen lokalen OpenAI-kompatiblen Stub und ruft die
echte `vibe`-CLI dagegen auf. Er braucht `vibe` im `PATH` und überspringt sich
sonst, auch bei `make test`; Mistral wird dabei nicht kontaktiert.

Lokal ohne Docker:

```bash
export MISTRAL_API_KEY=...
export VIBE_WORKSPACE=$PWD
make run
```

## Grenzen

- Das Restkontingent ist nicht abfragbar; `vibe_usage` zeigt nur die Läufe
  dieses Bridges. Die Kosten aus `export.json` sind indikativ.
- `analyze` kann nicht im ganzen Repo suchen. Es liest die übergebenen Pfade;
  ohne `paths` bleibt nur, was im Prompt steht.
- Eine fortgesetzte Session liefert die komplette Historie zurück; als Antwort
  zählt die letzte Assistant-Nachricht des Laufs.
- Parallele Läufe sind begrenzt (`VIBE_MAX_CONCURRENT`, Default 2), und es
  läuft höchstens ein `code`/`refactor`-Lauf zugleich. Ist der Bridge ausgelastet,
  antwortet das Tool sofort mit einem Fehler statt zu warten.
