#!/usr/bin/python3
"""pigod fan bot: temperature-controlled PWM fan with a Telegram remote, plus
a watcher that announces newly opened CEnT-S@HOME seats.

Environment (from /etc/pigod/fanbot.env):
  TELEGRAM_BOT_TOKEN   bot token from @BotFather
  FAN_BOT_PASSWORD     password a chat must send once to be authorized
  FAN_GPIO             BCM pin of the fan transistor (default 17)
State lives in $STATE_DIRECTORY (systemd) or /var/lib/pigod-fanbot.
"""
from __future__ import annotations

import hmac
import json
import logging
import os
import signal
import threading
import time
from dataclasses import dataclass
from datetime import datetime, timedelta, timezone
from html.parser import HTMLParser
from pathlib import Path
from urllib import error, parse, request

log = logging.getLogger("fanbot")
STATE = Path(os.environ.get("STATE_DIRECTORY", "/var/lib/pigod-fanbot"))
STOP = threading.Event()


def write_json(path: Path, value) -> None:
    tmp = path.with_suffix(".tmp")
    tmp.write_text(json.dumps(value, ensure_ascii=False) + "\n", encoding="utf-8")
    tmp.replace(path)


def read_json(path: Path, default):
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except FileNotFoundError:
        return default
    except (OSError, ValueError):
        log.exception("cannot read %s", path)
        return default


# ---------------- fan ----------------

@dataclass(frozen=True)
class Curve:
    on_c: float = 59.0     # start above this
    off_c: float = 57.0    # stop below this (hysteresis)
    max_c: float = 75.0    # full speed at/above this
    duty_min: float = 0.25
    duty_max: float = 1.0
    step: float = 0.10     # max duty change per tick
    alpha: float = 0.30    # temperature smoothing
    tick: float = 5.0


class Fan:
    """Modes: auto (curve), on (full), off (until a deadline, then auto), manual (fixed duty).

    The mode is saved to disk, so a restart (deploy, reboot) keeps an
    "off for 8 hours" or a manual speed instead of falling back to auto.
    """

    def __init__(self, pin: int, curve: Curve = Curve(), state_file: Path | None = None):
        self.curve = curve
        self.lock = threading.RLock()
        self.state_file = state_file
        self.mode = "auto"
        self.manual = 0.0
        self.off_until: datetime | None = None
        self._load()
        self.temp: float | None = None
        self.smooth: float | None = None
        self.duty = 0.0
        self.running_auto = False
        self.device = None
        try:
            from gpiozero import PWMOutputDevice
            self.device = PWMOutputDevice(pin, frequency=200, initial_value=0)
        except Exception:  # no GPIO (not a Pi, or pin busy): keep the bot usable
            log.exception("fan GPIO unavailable; running without a fan")

    def _load(self) -> None:
        if self.state_file is None:
            return
        st = read_json(self.state_file, {})
        mode = st.get("mode", "auto")
        if mode not in ("auto", "on", "off", "manual"):
            return
        until = st.get("off_until")
        if mode == "off":
            try:
                self.off_until = datetime.fromisoformat(until)
            except (TypeError, ValueError):
                return
            if self.off_until <= datetime.now(timezone.utc):
                self.off_until = None
                return
        self.mode = mode
        self.manual = float(st.get("manual", 0.0))
        log.info("restored fan mode %s%s", mode, f" until {until}" if self.off_until else "")

    def _save(self) -> None:
        if self.state_file is None:
            return
        try:
            write_json(self.state_file, {
                "mode": self.mode,
                "manual": self.manual,
                "off_until": self.off_until.isoformat() if self.off_until else None,
            })
        except OSError:
            log.exception("cannot save fan state")

    @staticmethod
    def read_temp() -> float:
        return int(Path("/sys/class/thermal/thermal_zone0/temp").read_text()) / 1000.0

    def _output(self, duty: float) -> None:
        self.duty = max(0.0, min(1.0, duty))
        if self.device is not None:
            self.device.value = self.duty

    def _auto_target(self, t: float) -> float:
        c = self.curve
        if self.running_auto and t <= c.off_c:
            self.running_auto = False
        elif not self.running_auto and t >= c.on_c:
            self.running_auto = True
        if not self.running_auto:
            return 0.0
        if t >= c.max_c:
            return c.duty_max
        ratio = (t - c.on_c) / (c.max_c - c.on_c)
        return max(c.duty_min, min(c.duty_max, c.duty_min + ratio * (c.duty_max - c.duty_min)))

    def _apply(self) -> None:
        if self.mode == "off" and self.off_until and datetime.now(timezone.utc) >= self.off_until:
            self.mode, self.off_until = "auto", None
            self._save()
        if self.mode == "on":
            self._output(self.curve.duty_max)
        elif self.mode == "off":
            self._output(0.0)
        elif self.mode == "manual":
            self._output(self.manual)
        elif self.smooth is not None:
            target = self._auto_target(self.smooth)
            diff = target - self.duty
            step = self.curve.step
            self._output(target if abs(diff) <= step else self.duty + (step if diff > 0 else -step))

    def loop(self) -> None:
        while not STOP.is_set():
            try:
                t = self.read_temp()
                with self.lock:
                    self.temp = t
                    a = self.curve.alpha
                    self.smooth = t if self.smooth is None else a * t + (1 - a) * self.smooth
                    self._apply()
            except Exception:
                log.exception("fan loop")
            STOP.wait(self.curve.tick)
        if self.device is not None:
            self.device.value = 0
            self.device.close()

    def set(self, mode: str, duty: float = 0.0) -> str:
        with self.lock:
            self.mode = mode
            self.off_until = None
            if mode == "off":
                self.off_until = datetime.now(timezone.utc) + timedelta(hours=8)
            if mode == "manual":
                self.manual = max(0.0, min(1.0, duty))
            self._save()
            self._apply()
            return {
                "on": "Fan on (full speed).",
                "off": "Fan off for 8 hours, then back to auto.",
                "auto": "Auto mode: speed follows the temperature.",
                "manual": f"Manual speed {self.manual:.0%}.",
            }[mode]

    def status(self) -> str:
        with self.lock:
            t = "?" if self.temp is None else f"{self.temp:.1f} °C"
            s = "?" if self.smooth is None else f"{self.smooth:.1f} °C"
            extra = ""
            if self.mode == "off" and self.off_until:
                extra = f" (auto at {self.off_until.astimezone().strftime('%H:%M')})"
            fan = "" if self.device is not None else "\n(no fan GPIO detected)"
            return f"Mode: {self.mode}{extra}\nTemperature: {t} (smoothed {s})\nFan: {self.duty:.0%}{fan}"


# ---------------- Telegram ----------------

class Telegram:
    def __init__(self, token: str):
        self.base = f"https://api.telegram.org/bot{token}/"

    def call(self, method: str, wait: float = 35, **params):
        data = parse.urlencode({k: v if isinstance(v, (str, int)) else json.dumps(v) for k, v in params.items()}).encode()
        with request.urlopen(request.Request(self.base + method, data=data), timeout=wait) as r:
            body = json.loads(r.read().decode())
        if not body.get("ok"):
            raise RuntimeError(f"telegram {method}: {body.get('description')}")
        return body["result"]

    def send(self, chat: int, text: str, keyboard: bool = False) -> None:
        params = {"chat_id": chat, "text": text}
        if keyboard:
            params["reply_markup"] = {
                "keyboard": [["ON", "OFF", "AUTO"], ["25%", "50%", "100%"], ["STATUS"]],
                "resize_keyboard": True,
            }
        try:
            self.call("sendMessage", wait=20, **params)
        except Exception:
            log.exception("send to %s failed", chat)


class Auth:
    def __init__(self, password: str, path: Path):
        self.password = password
        self.path = path
        self.lock = threading.Lock()
        self.chats = {int(c) for c in read_json(path, [])}

    def ok(self, chat: int) -> bool:
        with self.lock:
            return chat in self.chats

    def all(self) -> list[int]:
        with self.lock:
            return sorted(self.chats)

    def try_login(self, chat: int, text: str) -> bool:
        if not self.password or not hmac.compare_digest(text.strip().encode(), self.password.encode()):
            return False
        with self.lock:
            self.chats.add(chat)
            write_json(self.path, sorted(self.chats))
        return True


HELP = (
    "/on — full speed\n/off — off for 8 hours\n/auto — follow temperature\n"
    "/speed 0-100 — fixed speed\n/status — current state"
)


def handle(fan: Fan, text: str) -> tuple[str, bool]:
    parts = text.strip().split()
    if not parts:
        return "Unknown command. /help", False
    cmd = parts[0].split("@", 1)[0].lower().lstrip("/")
    if cmd in ("start", "help"):
        return HELP, True
    if cmd in ("on", "off", "auto"):
        return fan.set(cmd), False
    if cmd == "status":
        return fan.status(), False
    if cmd.endswith("%") or cmd == "speed":
        raw = cmd[:-1] if cmd.endswith("%") else (parts[1] if len(parts) > 1 else "")
        try:
            v = float(raw)
        except ValueError:
            return "Usage: /speed 0-100", False
        return fan.set("manual", v / 100 if v > 1 else v), False
    return "Unknown command. /help", False


def bot_loop(tg: Telegram, auth: Auth, fan: Fan) -> None:
    offset = 0
    while not STOP.is_set():
        try:
            tg.call("deleteWebhook", wait=20, drop_pending_updates="false")
            break
        except Exception:
            log.exception("telegram not reachable yet")
            STOP.wait(10)
    log.info("telegram bot started")
    while not STOP.is_set():
        try:
            updates = tg.call("getUpdates", wait=40, offset=offset, timeout=25)
        except error.HTTPError as e:
            if e.code == 409:
                log.error("another instance uses this bot token (HTTP 409); retrying in 60 s")
                STOP.wait(60)
            else:
                log.warning("telegram HTTP %s", e.code)
                STOP.wait(5)
            continue
        except Exception as e:
            log.warning("telegram poll failed: %s", e)
            STOP.wait(5)
            continue
        for u in updates:
            offset = max(offset, u["update_id"] + 1)
            msg = u.get("message") or u.get("edited_message")
            if not msg or "text" not in msg:
                continue
            chat, text = msg["chat"]["id"], msg["text"]
            if not auth.ok(chat):
                if auth.try_login(chat, text):
                    try:
                        tg.call("deleteMessage", wait=10, chat_id=chat, message_id=msg["message_id"])
                    except Exception:
                        pass
                    log.info("chat %s authorized", chat)
                    tg.send(chat, "Access granted.\n\n" + HELP, keyboard=True)
                else:
                    log.info("unauthorized message from %s", chat)
                    tg.send(chat, "Please send the access password.")
                continue
            reply, keyboard = handle(fan, text)
            log.info("chat %s: %s", chat, text[:40])
            tg.send(chat, reply, keyboard=keyboard)


# ---------------- CEnT-S@HOME seats ----------------

CENT_URL = "https://testcisia.it/calendario.php?tolc=cents&lingua=inglese&l=gb"


class Rows(HTMLParser):
    def __init__(self):
        super().__init__()
        self.rows: list[list[str]] = []
        self.row: list[str] | None = None
        self.cell: list[str] | None = None

    def handle_starttag(self, tag, attrs):
        if tag == "tr":
            self.row = []
        elif tag == "td" and self.row is not None:
            self.cell = []

    def handle_data(self, data):
        if self.cell is not None:
            self.cell.append(data)

    def handle_endtag(self, tag):
        if tag == "td" and self.row is not None and self.cell is not None:
            self.row.append(" ".join("".join(self.cell).split()))
            self.cell = None
        elif tag == "tr" and self.row is not None:
            if self.row:
                self.rows.append(self.row)
            self.row = None


def cent_slots() -> dict[str, dict]:
    req = request.Request(CENT_URL, headers={"User-Agent": "Mozilla/5.0"})
    with request.urlopen(req, timeout=30) as r:
        html = r.read().decode("utf-8", "replace")
    p = Rows()
    p.feed(html)
    slots = {}
    for row in p.rows:
        if len(row) != 8 or row[0].upper() != "CENT@HOME":
            continue
        try:
            seats = int(row[5])
        except ValueError:
            continue
        state = row[6].upper()
        if "CLOSED" in state or "NOT" in state:
            seats = 0
        key = f"{row[7]}|{row[1]}|{row[3]}"
        slots[key] = {"date": row[7], "university": row[1], "city": row[3], "seats": seats}
    return slots


def cent_loop(tg: Telegram, auth: Auth) -> None:
    path = STATE / "cent-seat-state.json"
    while not STOP.is_set():
        try:
            current = cent_slots()
            previous = read_json(path, None)
            if previous is not None:
                for key, s in current.items():
                    if s["seats"] > int(previous.get(key, 0)):
                        text = (
                            "ظرفیت CEnT-S@HOME باز شد!\n"
                            f"تاریخ: {s['date']}\nدانشگاه: {s['university']}\n"
                            f"شهر: {s['city']}\nظرفیت فعلی: {s['seats']}\n{CENT_URL}"
                        )
                        for chat in auth.all():
                            tg.send(chat, text)
            write_json(path, {k: s["seats"] for k, s in current.items()})
            log.info("checked %d CEnT-S@HOME slots", len(current))
        except Exception as e:
            log.warning("CEnT check failed: %s", e)
        STOP.wait(30 * 60)


def main() -> int:
    logging.basicConfig(level=logging.INFO, format="%(levelname)s %(message)s")
    token = os.environ.get("TELEGRAM_BOT_TOKEN", "")
    if not token:
        log.error("TELEGRAM_BOT_TOKEN is not set")
        return 1
    STATE.mkdir(parents=True, exist_ok=True)
    fan = Fan(int(os.environ.get("FAN_GPIO", "17")), state_file=STATE / "fan-state.json")
    tg = Telegram(token)
    auth = Auth(os.environ.get("FAN_BOT_PASSWORD", ""), STATE / "authorized-chat-ids.json")
    for sig in (signal.SIGTERM, signal.SIGINT):
        signal.signal(sig, lambda *_: STOP.set())
    threads = [
        threading.Thread(target=fan.loop, name="fan", daemon=True),
        threading.Thread(target=bot_loop, args=(tg, auth, fan), name="telegram", daemon=True),
        threading.Thread(target=cent_loop, args=(tg, auth), name="cent", daemon=True),
    ]
    for t in threads:
        t.start()
    STOP.wait()
    threads[0].join(timeout=10)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
