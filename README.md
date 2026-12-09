# Penlumen Exams (AES)

The **Assessment Management System**: tests, continuous assessment (CA) and
exams. Students sit computer-based tests, objective questions mark
themselves, teachers mark theory answers, and the scores go onto each
student's report card.

| | |
|---|---|
| **Language** | Go |
| **Framework** | Go's standard library (`net/http`, `html/template`) |
| **Database** | SQLite (one file, nothing to install) or PostgreSQL |
| **Pages** | Server-rendered with Tailwind, and small browser scripts |
| **Runs as** | One program: `aes.exe` on Windows, `aes` on Linux, or a Docker image |
| **Status** | In use |
| **Repository** | `penlumen/penlumen.aes` |

Exams works **on its own** (it keeps its own students, staff, classes and
terms) or **connected to [Penlumen School](https://github.com/penlumen/penlumen.sms)**. When connected, people
sign in through the school portal, Exams copies the school's people and
classes from it, and sends scores to its report cards.
[`sms/docs/integrations.md`](https://github.com/penlumen/penlumen.sms/blob/master/docs/integrations.md) is the contract.

---

## What it does

**Setting assessments**

- **Assessments:** a CA test, an examination, or both, for one class and
  subject, with its timing and report marks.
- **Questions:** objective and theory (essay), with formatted text and
  pictures. **Groups** share a name and description (a comprehension
  passage, say). Import and export as CSV.
- **"Answer any N":** Section B can be "answer any 4 of 7", and so can each
  theory group. Each student's best answers count, and the total follows.
- **Corrections while live:** questions (text, options, right answer, marks)
  and details can be corrected after students start, until scores are sent.
  Students who have finished are marked again.

**Sitting them**

- **One question at a time.** Answers save as students go and wait on the
  device if the connection drops. The server keeps the timer.
- **Safe Exam Browser (optional):** an exam can require
  [SEB](https://safeexambrowser.org). Exams makes each exam's SEB file, a
  general file named after the school that opens the sign-in page, and an
  "Open in SEB" button.
- **Camera, microphone and screen monitoring (optional):** students share all
  three to start. Leaving the page, talking or a device turning off raises an
  alert and keeps a short **video clip** of the camera and screen, from a few
  seconds before the alert to a few seconds after.

**Invigilating and marking**

- **Monitoring:** who is writing, offline, has left the page or hasn't
  started, with extra time for one student or everyone, and **live view** of
  a student's camera and screen (not recorded).
- **Evidence:** each student's alerts with their clips. Deleted once scores
  are sent, or 30 days after the exam closes.
- **Marking:** objective answers mark themselves. Teachers mark theory
  answers script by script, with the student's name and reg number, against
  the marking guide.

**Results**

- **Scores to report cards** in Penlumen School, scaled to the report (24/30
  on a test worth 10 CA marks becomes 8), or exported as CSV.
- **Reports:** averages, pass rates, the spread of scores and how each
  question went.

**Running the server**

- **Settings page** for the address, time zone, Penlumen School connection
  and Safe Exam Browser file.
- **Updates itself** from **Settings › Updates**. While an exam is live it
  waits, unless an administrator chooses **Update anyway**.

---

## Running it in production

### Hosted by Penlumen

If Penlumen hosts your school portal, ask Penlumen about running Exams with
it. Most schools run Exams themselves, on a school computer, so exams don't
depend on the school's internet connection.

### Self-hosted on a server

For exams over the internet, or one server for several campuses. Use a
Linux server with an address such as `exams.school.ng`, behind a reverse
proxy that does HTTPS (Caddy, Nginx or a cloud load balancer).

1. **Download Exams** from the
   [latest release](https://github.com/penlumen/penlumen.aes/releases/latest)
   (`aes-linux-amd64` or `aes-linux-arm64`) and install it as a service:

   ```bash
   sudo mkdir -p /opt/exams
   sudo mv aes-linux-amd64 /opt/exams/aes && sudo chmod +x /opt/exams/aes
   sudo useradd --system --home /opt/exams exams && sudo chown -R exams /opt/exams
   ```

   `/etc/systemd/system/exams.service`:

   ```ini
   [Unit]
   Description=Penlumen Exams
   After=network-online.target

   [Service]
   User=exams
   WorkingDirectory=/opt/exams
   ExecStart=/opt/exams/aes
   Restart=always

   [Install]
   WantedBy=multi-user.target
   ```

2. **Set the address** in `/opt/exams/.env` (it's made on the first start;
   see [Settings](#settings)):

   ```
   AES_BASE_URL=https://exams.school.ng
   AES_HTTPS_ADDR=off
   AES_ADDR=127.0.0.1:8080
   ```

3. **Start it** and follow the logs:

   ```bash
   sudo systemctl enable --now exams
   journalctl -u exams -f
   ```

4. **Put HTTPS in front.** With Caddy:

   ```
   exams.school.ng {
       reverse_proxy localhost:8080
   }
   ```

5. **Set it up** at `https://exams.school.ng`: the school's name, the first
   administrator, and **on its own** or **with Penlumen School** (see
   [Integrations](#integrations)). The school's secrets can only be entered on
   this first page from the server itself, so do this step there (an SSH
   tunnel works), or set them in `.env`.

**With Docker and PostgreSQL** instead of the binary: settings come from the
environment, and `SESSION_SECRET` must be set (there's no settings file in
the container).

```bash
git clone https://github.com/penlumen/penlumen.aes.git && cd penlumen.aes
cat > .env <<'EOF'
SESSION_SECRET=<a long random string: openssl rand -base64 48>
AES_BASE_URL=https://exams.school.ng
AES_HTTPS_ADDR=off
EOF
docker compose --profile app up -d --build
```

This runs Postgres and Exams on port 8080. For a managed database set
`DATABASE_URL=postgres://user:password@host:5432/penlumen_ams?sslmode=require`.

**Keeping it running**

- **Updates:** with the binary, **Settings › Updates** (the `exams` user owns
  the folder, so Exams can replace itself). With Docker:
  `git pull && docker compose --profile app up -d --build`.
- **Backups:** SQLite: stop Exams and copy `penlumen_aes.db` and `.env`.
  Postgres: `pg_dump`.
- **Logs:** `journalctl -u exams` or `docker compose logs -f app`.

### On a school computer

The simplest set-up, and it works without internet. One dependable computer
at the school is the main server (a desktop in the ICT lab or office: 4 GB
RAM, any recent Windows or Linux). Students' computers and phones open Exams
in their browser over the school's network, and nothing is installed on
them.

1. **Download Exams** from the
   [latest release](https://github.com/penlumen/penlumen.aes/releases/latest):
   `aes-windows-amd64.exe` for Windows (or `aes-linux-amd64`). `SHA256SUMS`
   is there to check it.

2. **Give it a folder,** such as `C:\Exams`. Exams keeps its settings
   (`.env`), database (`penlumen_aes.db`) and certificates there.

3. **Start it** with a double-click. A window says Exams is running and the
   browser opens at http://localhost:8080. Closing the window stops Exams.
   - The first time, Windows may warn about an unrecognised app: choose
     **More info › Run anyway**.
   - When asked, **allow network access on private networks**, so students'
     computers can reach Exams.

4. **Set it up:** the school's name, the first administrator, and **on its
   own** or **with Penlumen School** (see [Integrations](#integrations)).

5. **Give the computer a fixed address.** Students open Exams at its network
   address, such as `http://192.168.1.20:8080`. Ask whoever runs the network
   to reserve that address for this computer, then set it under **Settings ›
   Address and time**.

6. **HTTPS for monitored exams.** Browsers only allow the camera, microphone
   and screen sharing on `https://` pages. Exams serves its own `https://` on
   port 8443 (`https://192.168.1.20:8443`) with a certificate it makes for the
   school. Each student computer trusts it once: open `/certificate` on it and
   follow the steps. Exams without monitoring work on plain `http://`.

7. **Safe Exam Browser (optional):** install
   [SEB](https://safeexambrowser.org) on the exam computers. In **Settings ›
   Safe Exam Browser**, type the address students use and download
   `<School name>.seb`. Opening it starts SEB on Exams' sign-in page.

**Keeping it running**

- **Power:** plug it in and turn off sleep (**Settings › System › Power ›
  Screen and sleep › Never**).
- **Start with Windows:** put a shortcut to `aes.exe` in `shell:startup`
  (Win+R, type `shell:startup`).
- **Backups:** every day, stop Exams, copy `penlumen_aes.db` and `.env` to a
  USB drive or cloud folder, and start it again. Keep `aes-ca.crt` and
  `aes-ca.key` too, or student computers will need the certificate again.
- **Updates:** **Settings › Updates** checks at start-up and every 6 hours.
  **Update now and restart** keeps settings and data. Update between exams.

---

## Running it locally

You need [Go](https://go.dev/dl/) 1.26 or newer.

1. **Get the code and start it.**

   ```bash
   git clone https://github.com/penlumen/penlumen.aes.git && cd penlumen.aes
   go run ./cmd/aes
   ```

   The first run makes `.env` (with a `SESSION_SECRET`) and `penlumen_aes.db`.

2. **With Penlumen School (optional):** run it (see
   [`sms/README.md`](https://github.com/penlumen/penlumen.sms#running-it-locally)), connect Exams in its
   **School Settings › Integrations › Exams** with
   `http://localhost:8080/auth/callback`, and use `http://localhost:5445` as
   the API address on Exams' setup page.

3. **With PostgreSQL (optional)** instead of SQLite:

   ```bash
   docker compose up -d db
   DATABASE_URL=postgres://ams:ams@localhost:5433/penlumen_ams?sslmode=disable go run ./cmd/aes
   ```

Open http://localhost:8080.

---

## Settings

Read from environment variables, then `.env` in the working folder, then
`.env` next to the program. Most can be changed in the app under
**Settings**, which rewrites `.env` and restarts Exams. Ones set as
environment variables show there as read-only.

| Setting | Default | What it is |
|---|---|---|
| `AES_ADDR` | `:8080` | Where plain `http://` listens |
| `AES_HTTPS_ADDR` | `:8443` | Where Exams' own `https://` listens; `off` behind a proxy |
| `AES_BASE_URL` | `http://localhost:8080` | The address people use (sign-in redirects, links, SEB files) |
| `AES_TIMEZONE` | `Africa/Lagos` | The school's time zone, for exam times |
| `SESSION_SECRET` | made on first run | Signs sign-in cookies. Keep it secret; changing it signs everyone out |
| `DATABASE_URL` | `sqlite:penlumen_aes.db` | A SQLite file, or a `postgres://` address |
| `SMS_ISSUER` | | Penlumen School's sign-in issuer: its `API_PUBLIC_URL` + `/api/v1/oidc` |
| `SMS_CLIENT_ID`, `SMS_CLIENT_SECRET` | | From **School Settings › Integrations › Exams**. Empty: Exams runs on its own |
| `SMS_WEBHOOK_SECRET` | | Checks Penlumen School's webhooks (optional) |
| `SMS_PORTAL_URL` | | The school portal's address, linked from Exams |

Exams was called AMS until December 2026. Settings named `AMS_*` (in `.env` or the
environment) still work, and saving from **Settings** renames them to `AES_*`. A
database or certificates from then (`penlumen_ams.db`, `ams-ca.crt`, …) are
kept and used: certificates get their new names on the next start, so student
computers don't need them again. Older versions still update themselves from
**Settings › Updates**.

---

## Integrations

Connecting Penlumen School:

1. In Penlumen School, as an administrator, open **School Settings ›
   Integrations › Exams**.
2. Add `<AES_BASE_URL>/auth/callback` as a redirect URI, create a client
   secret and switch the app on.
3. In Exams, enter the API address, client ID and secret on the setup page or
   under **Settings › Penlumen School**, and press **Test connection**.

| What | How |
|---|---|
| Sign-in | OpenID Connect, authorization code with PKCE, at `SMS_ISSUER` |
| School data | Data API with a client credentials token (`school.read`) |
| Scores | Scores API (`results.write`), one `source_id` per assessment |
| Changes in Penlumen School | Webhooks (`student.*`, `class.*`, `staff.*`), signed with `SMS_WEBHOOK_SECRET` |

Exams copies classes, terms, students and staff on start, every 10 minutes,
and straight away on a webhook. Penlumen School stays the master for its
people. Everyone can also sign in with an Exams password or PIN, so exams go
on if the portal is down. Without Penlumen School, administrators add people
on the **People** page (or import CSV), and scores export as CSV.

---

## Architecture

```
  Students' browsers ──┐                      ┌──▶ SQLite file
  (school network or   │   ┌───────────────┐  │    or PostgreSQL
   internet)           ├──▶│     Exams     │──┤
  Staff browsers ──────┘   │  one program  │  └──▶ .env, certificates
                           └──────┬─▲──────┘
           sign-in, Data API,     │ │ webhooks
           Scores API             ▼ │
                       ┌────────────┴────────┐
                       │  Penlumen School    │  (optional)
                       └─────────────────────┘
```

- **One program.** Templates, styles, scripts and migrations are built into
  one binary with no C compiler needed (pure-Go SQLite), so it runs from a
  double-click.
- **SQLite by default, Postgres when needed.** The same SQL runs on both;
  migrations run at start.
- **Its own copy of the school,** so exams don't depend on the portal.
- **The browser does the heavy work for monitoring:** noise detection and
  recording happen on the student's computer; only alerts, short clips and
  (while watched) live pictures are sent.
- **Its own certificate authority** gives `https://` on a school network with
  no internet, which camera and screen sharing need.
- **Releases and self-update** through GitHub releases, so a school with no
  IT staff stays up to date.

### Main data

| Table | What it holds |
|---|---|
| `classes`, `terms`, `students`, `users` | The school (Exams' own, or copied from Penlumen School) |
| `assessments`, `sections`, `question_groups`, `questions` | Assessments, Section A/B, groups and questions (with "answer any N") |
| `attempts`, `responses` | Each student's sitting and answers, with marks and comments |
| `images` | Pictures in questions and answers |
| `monitoring`, `snapshots`, `recordings` | Alerts, the start photo, and video clips |
| `sessions`, `settings` | Sign-ins, and the school's name and set-up |

---

## Project layout

| Folder | What's in it |
|---|---|
| `cmd/aes` | The program: start-up, the Windows window, restarts and self-update |
| `internal/config` | Settings from the environment and `.env` |
| `internal/db` | Opening SQLite or Postgres, and migrations (`migrations/sqlite`, `migrations/postgres`) |
| `internal/auth` | Signing in through Penlumen School, and session cookies |
| `internal/schoolsync` | Copying the school from Penlumen School |
| `internal/directory` | What pages read about the school |
| `internal/sms` | Client for Penlumen School's Data API and Scores API |
| `internal/store` | Every database query, as SQL both databases understand |
| `internal/marking` | Marking and scaling to the report (a good first read) |
| `internal/seb` | Safe Exam Browser checks and settings files |
| `internal/tlscert` | Exams' certificate authority and `https://` certificate |
| `internal/update` | Checking GitHub releases and replacing the program |
| `internal/web` | Routes, pages (`templates/`), styles and browser scripts (`static/`) |

---

## Development

| Command | What it does |
|---|---|
| `go run ./cmd/aes` | Runs Exams on http://localhost:8080 |
| `go test ./...` | All tests (end-to-end ones on a fresh SQLite file each) |
| `gofmt -l .` | Lists files that need formatting (CI fails on any) |
| `go vet ./...` | Static checks |
| `docker compose up -d db` | Postgres on port 5433 |
| `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=dev" -o aes.exe ./cmd/aes` | Builds the program as releases do (a `dev` build doesn't update itself) |

The end-to-end tests in `internal/web` run the whole app against a fake
Penlumen School. To run them on Postgres too, use a database they may wipe,
never a real one:

```bash
AES_TEST_DATABASE_URL=postgres://ams:ams@localhost:5433/penlumen_ams?sslmode=disable go test ./...
```

**CI and releases:** every push runs formatting, `go vet` and the tests on
Postgres. Every push to `master` that passes becomes a release with Windows
and Linux builds and `SHA256SUMS`. Schools get it from **Settings › Updates**.
See [CONTRIBUTING.md](CONTRIBUTING.md).

**Versions:** the `VERSION` file holds the first two numbers (`1.0`), and each
release adds one to the last (1.0.19, 1.0.20, …). Change `VERSION` to `1.2`
and the next release is 1.2.0, then 1.2.1. The number can only go up, since
installed copies update only to a higher one; the release stops if it would
go down.

---

## Status and plan

In use. Released continuously from `master`; each release's notes are its
commit message. New work is tracked in the repository's issues and pull
requests.
