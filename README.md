**Русский** (English version below)

# sipconf: SIP-сервер конференций

Без `-auth` принимаются любые логин и пароль. Все, кто набрал один и тот же номер, попадают в одну комнату.

## Сборка и запуск (Go 1.21+)
    go build -o sipconf .        # Windows: go build -o sipconf.exe .
    ./sipconf                    # SIP на UDP 5060
    ./sipconf -ip 203.0.113.10 -rtp-min 20000 -rtp-max 20200

Кросс-компиляция:

    GOOS=windows GOARCH=amd64 go build -o sipconf.exe .
    GOOS=linux   GOARCH=arm64 go build -o sipconf-arm64 .
    GOOS=darwin  GOARCH=arm64 go build -o sipconf-mac .

## G.729
    ./sipconf -g729

G.729A, 8 кбит/с, без Annex B (VAD). Выключен по умолчанию, смешивается с другими кодеками. Заметно нагружает процессор.
SMS и внутриполосный DTMF по G.729 не работают, используйте RFC 4733 или SIP INFO. Код кодека: `g729/` (MIT).

## STUN и G.722 (по умолчанию выключены)
    ./sipconf -g722
    ./sipconf -stun stun.l.google.com:19302

- `-g722`: широкополосный звук 16 кГц. Комнаты смешивают G.722 и G.711 вместе.
- `-stun`: сервер узнаёт свой внешний адрес и сообщает его клиентам с публичными IP; локальные получают локальный.
  UDP 5060 и RTP-порты всё равно нужно пробросить на роутере. Симметричный NAT не поддерживается.
  Флаг `-ip` имеет приоритет над STUN.

## Аутентификация
    ./sipconf -auth users.txt

Файл: по паре `логин:пароль` в строке, строки с `#` пропускаются.

    # users.txt
    201:длинный-пароль-1
    202:длинный-пароль-2

- Проверяются регистрация, звонки и MESSAGE (SIP digest). Имя в софтфоне должно совпадать с логином авторизации.
- Файл перечитывается раз в минуту. У удалённых и тех, кому сменили пароль, снимается регистрация и разрываются вызовы.
- Если файл не читается или в нём ошибка, остаётся прежний список. Пустой файл отключает всех.
- После 5 неверных паролей IP блокируется на 5 минут (это затронет всех за тем же NAT).
- Защитите файл: `chmod 600 users.txt`. Трафик не шифруется.

## PIN-коды
    ./sipconf -pins 100:1234,200:5678     # PIN только у комнат 100 и 200
    ./sipconf -pin 4321                   # общий PIN для всех комнат
    ./sipconf -pin 4321 -pins 100:1234    # у комнаты 100 свой PIN

Абонент набирает `комната*PIN`, например `100*1234`. После 5 ошибок IP блокируется на 5 минут.
PIN передаётся открытым текстом и виден в списке процессов на сервере.

## Кодеки
`-pcmu` и `-pcma` включены по умолчанию, `-g722` выключен. Пример (только G.722 и A-law):

    ./sipconf -g722 -pcmu=false

## Звонки, сообщения и SMS
| Флаг | По умолчанию | Назначение |
|---|---|---|
| `-calls` | true | звонки между зарегистрированными логинами; отключить: `-calls=false` |
| `-messages` | false | пересылка SIP MESSAGE между пользователями |
| `-sms` | false | SMS по ETSI ES 201 912, protocol 1 |
| `-smsc` | 9000 | номер SMS-центра |
| `-sms-users` | пусто | логины, получающие сообщения как SMS, а не SIP MESSAGE |

    ./sipconf -messages -sms -smsc 9000 -sms-users 201,202

Если набранный номер совпадает с зарегистрированным логином, это личный звонок, иначе конференция.

### Зарезервированные комнаты
    ./sipconf -rooms 100,200

Если список задан, конференции есть **только** под этими номерами (и номерами из `-pins`). Другой номер, не принадлежащий зарегистрированному пользователю, получает `404 Not Found`.
Под номерами комнат нельзя зарегистрироваться (`403 Forbidden`).
Номера из `-pins` и номер SMS-центра резервируются автоматически.

### SMS
- На телефоне или DECT-базе за VoIP-шлюзом укажите номер SMS-центра из `-smsc`.
- Нужен G.711 без подавления тишины (VAD), эхоподавления и сжатия на шлюзе.
- Входящая SMS: сервер звонит с номера SMS-центра, телефон должен сам принять вызов по FSK.
- Отправителем в SMS могут быть только цифры, поэтому используйте цифровые логины.
- Получателям из `-sms-users` можно писать и из софтфона (SIP MESSAGE), даже без `-messages`.
- Длинный текст приходит несколькими отдельными SMS. Очередь хранится в памяти и теряется при перезапуске.
- SMS идёт по G.711. Для устройств, умеющих только G.722, есть `-sms-g722` (выключен по умолчанию).
- Если SMS так и не доставлена, отправитель получает уведомление (SIP MESSAGE или SMS). Попытки настраиваются: `-sms-retries 10 -sms-retry-interval 1m` (значения по умолчанию).
- Protocol 2 не поддерживается.
- Время в SMS берётся по поясу сервера. Если сервер живёт в UTC, задайте `-timezone Europe/Moscow` или `-timezone +03:00`.
- Если получатель не найден, отправитель получает SMS с объяснением. Язык: `-sms-lang en` (по умолчанию) или `ru`.

## Сервер за NAT
    ./sipconf -ip 203.0.113.10 -localnet 192.168.1.0/24,10.8.0.0/24
    ./sipconf -ip 203.0.113.10 -localnet 192.168.1.0/24 -local-ip 192.168.1.5

- `-ip`: внешний адрес для клиентов из интернета.
- `-localnet`: сети, клиенты из которых получают локальный адрес.
- `-local-ip`: какой адрес им отдавать. Без флага определяется сам для каждой сети. Если задан без `-localnet`, локальными считаются все частные сети.
- Без `-localnet` и `-local-ip` адрес из `-ip` получают все.

## Ограничения по времени
    ./sipconf -max-call 1h -user-max-call 201:10m,202:0 -reg-timeout 2m -rtp-timeout 30s

Время задаётся в секундах (`90`) или с единицами: `10s`, `20m`, `30h`, `1h30m`.

- `-max-call`: предел длительности звонка для каждого участника (по умолчанию нет).
- `-user-max-call`: свой предел для логина, заменяет общий; `0` означает без ограничения. В личном звонке действует меньший из двух.
- `-reg-timeout`: сколько живёт регистрация без обновления (по умолчанию 1h).
- `-rtp-timeout`: через сколько без звука от участника завершить вызов, например при пропаже интернета (по умолчанию 5m, `0` — никогда). Для удержания без звука не меньше 30 минут. Если телефоны не шлют RTP при тишине (VAD), не делайте значение маленьким.

## Ограничения количества
    ./sipconf -max-users 50 -max-calls 10 -calls-per-user 1,201:3,admin:0

- `-max-users`: сколько логинов может быть зарегистрировано одновременно; лишним `503`. Участники без регистрации не считаются.
- `-max-calls`: число одновременных разговоров (личный звонок или непустая комната); сверх лимита `503`. Присоединиться к идущей конференции можно.
- `-calls-per-user`: число звонков на логин; первое число общее, `логин:N` задаёт свой лимит. Сверх лимита `486`.
- `0` означает без ограничения (по умолчанию). SMS не считаются.

## Логи
События звонков всегда выводятся с числом активных разговоров (личный звонок или непустая комната) и участников.

    ./sipconf -log-users -logfile sipconf.log

- `-log-users`: подключение и отключение пользователей (регистрация): логин, IP, User-Agent и число зарегистрированных.
- `-logfile`: все сообщения программы дописываются в файл и выводятся на экран. Для ротации в logrotate используйте `copytruncate`.
- Если телефон пропал без отмены регистрации по UDP, отключение видно после её истечения (см. `-reg-timeout`).

## SIP по TCP
    ./sipconf -tcp

SIP принимается по UDP и TCP на одном адресе `-listen`; в софтфоне выберите транспорт TCP. RTP всегда идёт по UDP.
Регистрация по TCP действует, пока открыто соединение. TLS не поддерживается. Откройте порт: `sudo ufw allow 5060/tcp`.

## DTMF
Поддерживаются RFC 4733 (RFC 2833), SIP INFO и тоны в звуке (inband), настраивать ничего не нужно.
RFC 4733 и INFO передаются всем остальным в комнате или собеседнику. Абоненты без `telephone-event` получают их как тоны.
Inband не преобразуется в события. SIP INFO передаётся дальше как RFC 4733 или тон, а не как INFO.

## Настройка софтфона (MicroSIP, Linphone, Zoiper)
- Домен/сервер: IP компьютера с sipconf
- Логин и пароль: любые (или из файла `-auth`)
- Транспорт: UDP (или TCP с `-tcp`); SRTP, ICE и STUN выключить
- Кодеки: PCMU, PCMA или G.722 (с флагом -g722)

Затем наберите номер комнаты, например 100.

## Порты (Linux, ufw)
    sudo ufw allow 5060/udp
    sudo ufw allow 10000:10200/udp

## Ограничения
- Только IPv4, G.711/G.722, аудио. Нет TLS, SRTP и видео.
- Диапазон по умолчанию вмещает около 100 участников.
- Без `-auth` любой может зарегистрироваться под чужим номером и получать его звонки и сообщения. Не открывайте сервер в интернет: используйте LAN или VPN.
- Если сервер за NAT, укажите внешний адрес в -ip и пробросьте порты. Для локальных клиентов добавьте `-localnet`.

---

# sipconf: SIP conference server

Without `-auth` any login and password are accepted. Everyone who dials the same number joins the same room.

## Build and run (Go 1.21+)
    go build -o sipconf .        # Windows: go build -o sipconf.exe .
    ./sipconf                    # SIP on UDP 5060
    ./sipconf -ip 203.0.113.10 -rtp-min 20000 -rtp-max 20200

Cross-compilation:

    GOOS=windows GOARCH=amd64 go build -o sipconf.exe .
    GOOS=linux   GOARCH=arm64 go build -o sipconf-arm64 .
    GOOS=darwin  GOARCH=arm64 go build -o sipconf-mac .

## G.729
    ./sipconf -g729

G.729A, 8 kbit/s, no Annex B (VAD). Off by default, mixes with the other codecs. Uses noticeably more CPU.
SMS and in-band DTMF do not work over G.729; use RFC 4733 or SIP INFO. Codec source: `g729/` (MIT).

## STUN and G.722 (off by default)
    ./sipconf -g722
    ./sipconf -stun stun.l.google.com:19302

- `-g722`: 16 kHz wideband audio. Rooms mix G.722 and G.711 together.
- `-stun`: the server discovers its public address and gives it to clients with public IPs; local clients get the local one.
  UDP 5060 and the RTP ports still need port forwarding. Symmetric NAT is not supported. `-ip` overrides STUN.

## Authentication
    ./sipconf -auth users.txt

The file holds one `login:password` pair per line; lines starting with `#` are skipped.

    # users.txt
    201:long-password-1
    202:long-password-2

- Registration, calls and MESSAGE are checked (SIP digest). The softphone user name must match the auth login.
- The file is reloaded every minute. Removed users and users with a changed password are unregistered and disconnected.
- If the file cannot be read or has an error, the previous list stays. An empty file blocks everyone.
- After 5 wrong passwords the IP is blocked for 5 minutes (this affects everyone behind the same NAT).
- Protect the file: `chmod 600 users.txt`. Traffic is not encrypted.

## Room PINs
    ./sipconf -pins 100:1234,200:5678     # PIN for rooms 100 and 200 only
    ./sipconf -pin 4321                   # common PIN for all rooms
    ./sipconf -pin 4321 -pins 100:1234    # room 100 has its own PIN

Dial `room*PIN`, for example `100*1234`. After 5 errors the IP is blocked for 5 minutes.
The PIN is sent in clear text and is visible in the process list on the server.

## Codecs
`-pcmu` and `-pcma` are on by default, `-g722` is off. Example (G.722 and A-law only):

    ./sipconf -g722 -pcmu=false

## Calls, messages and SMS
| Flag | Default | Purpose |
|---|---|---|
| `-calls` | true | calls between registered logins; disable with `-calls=false` |
| `-messages` | false | SIP MESSAGE relay between users |
| `-sms` | false | SMS per ETSI ES 201 912, protocol 1 |
| `-smsc` | 9000 | SMS centre number |
| `-sms-users` | empty | logins that receive messages as SMS instead of SIP MESSAGE |
| `-timezone` | server zone | SMS time zone, e.g. `Europe/Moscow` or `+03:00` |
| `-sms-lang` | en | language of the "not delivered" SMS: `en` or `ru` |

    ./sipconf -messages -sms -smsc 9000 -sms-users 201,202

If the dialled number matches a registered login it is a private call, otherwise a conference.

### Reserved rooms
    ./sipconf -rooms 100,200

When the list is set, **only** these numbers (and those in `-pins`) are conferences. Any other number that is not a registered user gets `404 Not Found`.
Nobody can register under a room number (`403 Forbidden`).
Numbers from `-pins` and the SMS centre number are reserved automatically.

### SMS
- Set the SMS centre number from `-smsc` on the phone or on the DECT base behind a VoIP gateway.
- Use G.711 with silence suppression (VAD), echo cancellation and compression disabled on the gateway.
- Incoming SMS: the server calls from the SMS centre number and the phone must answer it itself using FSK.
- The SMS sender can only contain digits, so use numeric logins.
- `-sms-users` recipients can also be messaged from a softphone (SIP MESSAGE), even without `-messages`.
- Long texts arrive as several separate SMS. The queue is kept in memory and lost on restart.
- If the recipient is not found, the sender gets an explanatory SMS.
- SMS uses G.711. For devices that only do G.722 there is `-sms-g722` (off by default).
- If an SMS cannot be delivered, the sender is notified (SIP MESSAGE or SMS). Attempts: `-sms-retries 10 -sms-retry-interval 1m` (defaults).
- Protocol 2 is not supported.

## Server behind NAT
    ./sipconf -ip 203.0.113.10 -localnet 192.168.1.0/24,10.8.0.0/24
    ./sipconf -ip 203.0.113.10 -localnet 192.168.1.0/24 -local-ip 192.168.1.5

- `-ip`: public address for internet clients.
- `-localnet`: networks whose clients get a local address.
- `-local-ip`: the address they get. Auto-detected per network by default. If set without `-localnet`, all private networks count as local.
- Without `-localnet` and `-local-ip` everyone gets the `-ip` address.

## Time limits
    ./sipconf -max-call 1h -user-max-call 201:10m,202:0 -reg-timeout 2m -rtp-timeout 30s

Durations are seconds (`90`) or have units: `10s`, `20m`, `30h`, `1h30m`.

- `-max-call`: maximum call duration per participant (none by default).
- `-user-max-call`: per-login limit replacing the common one; `0` means unlimited. In a private call the shorter limit applies.
- `-reg-timeout`: how long a registration lives without refresh (default 1h).
- `-rtp-timeout`: end a call after this long without audio from a participant, e.g. lost internet (default 5m, `0` = never). On hold without audio it is at least 30 minutes. Do not set it low if phones stop sending RTP during silence (VAD).

## Quotas
    ./sipconf -max-users 50 -max-calls 10 -calls-per-user 1,201:3,admin:0

- `-max-users`: how many logins may be registered at once; extra ones get `503`. Callers who do not register are not counted.
- `-max-calls`: simultaneous calls (a private call or a non-empty room); above it `503`. Joining a running conference is allowed.
- `-calls-per-user`: calls per login; the bare number is common, `login:N` overrides it. Above it `486`.
- `0` means unlimited (default). SMS sessions are not counted.

## Logs
Call events always show the number of active calls (a private call or a non-empty room) and participants.

    ./sipconf -log-users -logfile sipconf.log

- `-log-users`: users connecting and disconnecting (registration): login, IP, User-Agent and the number of registered users.
- `-logfile`: all program messages are appended to the file and still printed. For rotation use `copytruncate` in logrotate.
- If a UDP phone vanishes without unregistering, the disconnect shows when the registration expires (see `-reg-timeout`).

## SIP over TCP
    ./sipconf -tcp

SIP is accepted over UDP and TCP on the same `-listen` address; select the TCP transport in the softphone. RTP always uses UDP.
A TCP registration lasts while the connection is open. TLS is not supported. Open the port: `sudo ufw allow 5060/tcp`.

## DTMF
RFC 4733 (RFC 2833), SIP INFO and in-band tones are supported; no configuration is needed.
RFC 4733 and INFO digits are passed to everyone else in the room or to the other party. Peers without `telephone-event` receive them as tones.
In-band tones are not converted to events. SIP INFO is forwarded as RFC 4733 or a tone, not as INFO.

## Softphone setup (MicroSIP, Linphone, Zoiper)
- Domain/server: IP of the computer running sipconf
- Login and password: any (or those from the `-auth` file)
- Transport: UDP (or TCP with `-tcp`); disable SRTP, ICE and STUN
- Codecs: PCMU, PCMA or G.722 (with `-g722`)

Then dial a room number, for example 100.

## Ports (Linux, ufw)
    sudo ufw allow 5060/udp
    sudo ufw allow 10000:10200/udp

## Limitations
- IPv4, G.711/G.722 audio only. No TLS, SRTP or video.
- The default port range holds about 100 participants.
- Without `-auth` anyone can register under someone else's number and receive their calls and messages. Do not expose the server to the internet: use a LAN or VPN.
- Behind NAT, set the public address with `-ip` and forward the ports. Add `-localnet` for local clients.
