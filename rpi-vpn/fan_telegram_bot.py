#!/usr/bin/env python3
from __future__ import annotations

import json
import hmac
import logging
import os
from datetime import datetime, timedelta, timezone
from html.parser import HTMLParser
from pathlib import Path
import threading
import time
from dataclasses import dataclass
from typing import Optional
from urllib import parse, request, error


CENT_CALENDAR_URL = (
    "https://testcisia.it/calendario.php?tolc=cents&lingua=inglese&l=gb"
)
CENT_CHECK_SECONDS = 30 * 60


class CentTableParser(HTMLParser):
    def __init__(self) -> None:
        super().__init__()
        self.rows: list[list[str]] = []
        self.row: Optional[list[str]] = None
        self.cell: Optional[list[str]] = None

    def handle_starttag(self, tag: str, attrs: list[tuple[str, Optional[str]]]) -> None:
        if tag == "tr":
            self.row = []
        elif tag == "td" and self.row is not None:
            self.cell = []

    def handle_data(self, data: str) -> None:
        if self.cell is not None:
            self.cell.append(data)

    def handle_endtag(self, tag: str) -> None:
        if tag == "td" and self.row is not None and self.cell is not None:
            self.row.append(" ".join("".join(self.cell).split()))
            self.cell = None
        elif tag == "tr" and self.row is not None:
            if self.row:
                self.rows.append(self.row)
            self.row = None


def fetch_cent_home_slots() -> dict[str, dict[str, object]]:
    req = request.Request(CENT_CALENDAR_URL, headers={"User-Agent": "Mozilla/5.0"})
    with request.urlopen(req, timeout=30) as resp:
        html = resp.read().decode("utf-8", "replace")
    parser = CentTableParser()
    parser.feed(html)

    slots = {}
    for row in parser.rows:
        if len(row) != 8 or row[0].upper() != "CENT@HOME":
            continue
        university, city, state, date = row[1], row[3], row[6].upper(), row[7]
        try:
            seats = int(row[5])
        except ValueError:
            continue
        key = f"{date}|{university}|{city}"
        slots[key] = {
            "date": date,
            "university": university,
            "city": city,
            "seats": seats if "CLOSED" not in state and "NOT" not in state else 0,
        }
    return slots

try:
    from gpiozero import PWMOutputDevice
except ImportError as exc:  # pragma: no cover
    PWMOutputDevice = None
    GPIOZERO_IMPORT_ERROR = exc
else:
    GPIOZERO_IMPORT_ERROR = None


@dataclass
class FanConfig:
    gpio_pin: int = 17
    pwm_frequency: int = 200
    poll_seconds: float = 5.0
    temp_on_c: float = 59.0
    temp_off_c: float = 57.0
    temp_max_c: float = 75.0
    duty_min: float = 0.25
    duty_max: float = 1.0
    duty_step: float = 0.10
    temp_smoothing: float = 0.30


class FanState:
    def __init__(self, config: FanConfig) -> None:
        self.config = config
        self.device: Optional[PWMOutputDevice] = None
        self.mode = "auto"
        self.manual_duty = 0.0
        self.current_temp: Optional[float] = None
        self.smoothed_temp: Optional[float] = None
        self.last_duty = 0.0
        self.off_until: Optional[datetime] = None
        self.auto_active = False
        # Command handlers may call helpers that also need the state lock.
        self.lock = threading.RLock()
        self.running = True

    def setup(self) -> None:
        if PWMOutputDevice is None:
            raise RuntimeError(
                "gpiozero is not installed. Install it with: sudo apt install python3-gpiozero"
            ) from GPIOZERO_IMPORT_ERROR
        self.device = PWMOutputDevice(self.config.gpio_pin, frequency=self.config.pwm_frequency, initial_value=0)

    def read_temp_c(self) -> float:
        with open("/sys/class/thermal/thermal_zone0/temp", "r", encoding="utf-8") as f:
            return int(f.read().strip()) / 1000.0

    def auto_duty(self, temp_c: float) -> float:
        if self.auto_active:
            if temp_c <= self.config.temp_off_c:
                self.auto_active = False
        elif temp_c >= self.config.temp_on_c:
            self.auto_active = True

        if not self.auto_active:
            return 0.0
        if temp_c >= self.config.temp_max_c:
            return self.config.duty_max
        span = self.config.temp_max_c - self.config.temp_on_c
        ratio = (temp_c - self.config.temp_on_c) / span
        duty = self.config.duty_min + ratio * (self.config.duty_max - self.config.duty_min)
        return max(self.config.duty_min, min(self.config.duty_max, duty))

    def set_output(self, duty: float) -> None:
        assert self.device is not None
        self.device.value = duty
        self.last_duty = duty

    def clear_off_if_expired(self) -> None:
        if self.mode == "off" and self.off_until is not None:
            now = datetime.now(timezone.utc)
            if now >= self.off_until:
                self.mode = "auto"
                self.off_until = None

    def apply_auto(self, temp_c: float) -> None:
        target = self.auto_duty(temp_c)
        difference = target - self.last_duty
        if abs(difference) <= self.config.duty_step:
            duty = target
        else:
            duty = self.last_duty + (
                self.config.duty_step if difference > 0 else -self.config.duty_step
            )
        self.set_output(duty)

    def loop(self) -> None:
        self.setup()
        while self.running:
            try:
                temp_c = self.read_temp_c()
                with self.lock:
                    self.clear_off_if_expired()
                    self.current_temp = temp_c
                    if self.smoothed_temp is None:
                        self.smoothed_temp = temp_c
                    else:
                        alpha = self.config.temp_smoothing
                        self.smoothed_temp = (
                            alpha * temp_c + (1.0 - alpha) * self.smoothed_temp
                        )
                    if self.mode == "auto":
                        self.apply_auto(self.smoothed_temp)
                    elif self.mode == "manual":
                        self.set_output(self.manual_duty)
                    elif self.mode == "off":
                        self.set_output(0.0)
                    elif self.mode == "on":
                        self.set_output(self.config.duty_max)
            except Exception:
                logging.exception("fan control loop failed")
            time.sleep(self.config.poll_seconds)
        if self.device is not None:
            self.device.value = 0
            self.device.close()

    def status_text(self) -> str:
        with self.lock:
            temp = "unknown" if self.current_temp is None else f"{self.current_temp:.1f}C"
            filtered = (
                "unknown"
                if self.smoothed_temp is None
                else f"{self.smoothed_temp:.1f}C"
            )
            return (
                f"mode={self.mode} temp={temp} filtered={filtered} "
                f"duty={self.last_duty:.2f}"
            )


class AuthStore:
    def __init__(self, password: str, path: str) -> None:
        self.password = password
        self.path = Path(path)
        self.lock = threading.Lock()
        self.chat_ids = self._load()

    def _load(self) -> set[int]:
        try:
            data = json.loads(self.path.read_text(encoding="utf-8"))
            return {int(chat_id) for chat_id in data}
        except FileNotFoundError:
            return set()
        except (OSError, TypeError, ValueError):
            logging.exception("failed to load authorized chat IDs")
            return set()

    def is_authorized(self, chat_id: int) -> bool:
        with self.lock:
            return chat_id in self.chat_ids

    def authorized_chat_ids(self) -> list[int]:
        with self.lock:
            return list(self.chat_ids)

    def authorize(self, chat_id: int, password: str) -> bool:
        if not hmac.compare_digest(password, self.password):
            return False
        with self.lock:
            self.chat_ids.add(chat_id)
            temporary = self.path.with_suffix(".tmp")
            temporary.write_text(
                json.dumps(sorted(self.chat_ids)) + "\n", encoding="utf-8"
            )
            temporary.replace(self.path)
        return True


class TelegramBot:
    def __init__(self, token: str, auth: AuthStore, fan: FanState) -> None:
        self.token = token
        self.auth = auth
        self.fan = fan
        self.base_url = f"https://api.telegram.org/bot{token}"
        self.offset = 0
        self.cent_state_path = Path(
            os.environ.get("CENT_STATE_FILE", "/home/pi/cent-seat-state.json")
        )

    def api(self, method: str, params: dict) -> dict:
        data = parse.urlencode(params).encode("utf-8")
        req = request.Request(f"{self.base_url}/{method}", data=data)
        with request.urlopen(req, timeout=30) as resp:
            return json.loads(resp.read().decode("utf-8"))

    def send_message(self, chat_id: int, text: str) -> None:
        logging.info("sending message to %s: %s", chat_id, text.replace("\n", " | "))
        self.api("sendMessage", {"chat_id": chat_id, "text": text})

    def send_menu(self, chat_id: int, text: str) -> None:
        keyboard = {
            "keyboard": [
                [{"text": "ON"}, {"text": "OFF"}],
                [{"text": "AUTO"}, {"text": "STATUS"}],
                [{"text": "25%"}, {"text": "50%"}, {"text": "100%"}],
            ],
            "resize_keyboard": True,
            "one_time_keyboard": False,
            "selective": False,
        }
        self.api(
            "sendMessage",
            {
                "chat_id": chat_id,
                "text": text,
                "reply_markup": json.dumps(keyboard),
            },
        )
        logging.info("sent keyboard to %s", chat_id)

    def delete_message(self, chat_id: int, message_id: int) -> None:
        try:
            self.api("deleteMessage", {"chat_id": chat_id, "message_id": message_id})
        except Exception:
            logging.warning("could not delete password message from %s", chat_id)

    def delete_webhook(self) -> None:
        self.api("deleteWebhook", {"drop_pending_updates": "false"})

    def check_cent_seats(self) -> None:
        current = fetch_cent_home_slots()
        try:
            previous = {
                key: int(value)
                for key, value in json.loads(
                    self.cent_state_path.read_text(encoding="utf-8")
                ).items()
            }
        except FileNotFoundError:
            previous = None
        except (OSError, TypeError, ValueError):
            logging.exception("failed to load CEnT seat state")
            previous = None

        if previous is not None:
            for key, slot in current.items():
                seats = int(slot["seats"])
                if seats <= previous.get(key, 0):
                    continue
                message = (
                    "ظرفیت CEnT-S@HOME باز شد!\n"
                    f"تاریخ: {slot['date']}\n"
                    f"دانشگاه: {slot['university']}\n"
                    f"شهر: {slot['city']}\n"
                    f"ظرفیت فعلی: {seats}\n"
                    f"{CENT_CALENDAR_URL}"
                )
                for chat_id in self.auth.authorized_chat_ids():
                    self.send_message(chat_id, message)

        self.cent_state_path.write_text(
            json.dumps({key: slot["seats"] for key, slot in current.items()}) + "\n",
            encoding="utf-8",
        )
        logging.info("checked %s CEnT-S@HOME slots", len(current))

    def cent_monitor_loop(self) -> None:
        while self.fan.running:
            try:
                self.check_cent_seats()
            except Exception:
                logging.exception("CEnT seat check failed")
            for _ in range(CENT_CHECK_SECONDS):
                if not self.fan.running:
                    return
                time.sleep(1)

    def parse_speed(self, arg: str) -> float:
        value = float(arg)
        if value > 1.0:
            value /= 100.0
        return max(0.0, min(1.0, value))

    def handle(self, chat_id: int, text: str) -> str:
        parts = text.strip().split()
        cmd = parts[0].split("@", 1)[0].lower()

        with self.fan.lock:
            if cmd in ("/start", "/help"):
                return (
                    "/on - fan on at full speed\n"
                    "/off - fan off\n"
                    "/auto - return to temperature control\n"
                    "/speed <0-100> - manual speed percent\n"
                    "/status - current state"
                )
            if cmd == "/on":
                self.fan.mode = "on"
                self.fan.set_output(self.fan.config.duty_max)
                return "fan on"
            if cmd == "/off":
                self.fan.mode = "off"
                self.fan.off_until = datetime.now(timezone.utc) + timedelta(hours=8)
                self.fan.set_output(0.0)
                return "fan off for 8 hours"
            if cmd == "/auto":
                self.fan.mode = "auto"
                temp = self.fan.current_temp if self.fan.current_temp is not None else self.fan.read_temp_c()
                self.fan.apply_auto(temp)
                return "auto mode enabled"
            if cmd == "/speed":
                if len(parts) < 2:
                    return "usage: /speed 0-100"
                duty = self.parse_speed(parts[1])
                self.fan.mode = "manual"
                self.fan.manual_duty = duty
                self.fan.set_output(duty)
                return f"manual speed set to {duty:.0%}"
            if cmd == "/status":
                return self.fan.status_text()
        return "unknown command"

    def handle_callback(self, chat_id: int, data: str) -> str:
        return "unsupported"

    def handle_button(self, chat_id: int, text: str) -> str:
        label = text.strip().upper()
        with self.fan.lock:
            if label == "ON":
                self.fan.mode = "on"
                self.fan.set_output(self.fan.config.duty_max)
                return "fan on"
            if label == "OFF":
                self.fan.mode = "off"
                self.fan.off_until = datetime.now(timezone.utc) + timedelta(hours=8)
                self.fan.set_output(0.0)
                return "fan off for 8 hours"
            if label == "AUTO":
                self.fan.mode = "auto"
                temp = self.fan.current_temp if self.fan.current_temp is not None else self.fan.read_temp_c()
                self.fan.apply_auto(temp)
                return "auto mode enabled"
            if label == "STATUS":
                return self.fan.status_text()
            if label.endswith("%"):
                duty = self.parse_speed(label[:-1])
                self.fan.mode = "manual"
                self.fan.manual_duty = duty
                self.fan.set_output(duty)
                return f"manual speed set to {duty:.0%}"
        return "unknown command"

    def run(self) -> None:
        while self.fan.running:
            try:
                self.delete_webhook()
                break
            except Exception:
                logging.exception("telegram startup failed; retrying")
                time.sleep(5)
        logging.info("telegram bot started")
        while self.fan.running:
            try:
                updates = self.api("getUpdates", {"timeout": 20, "offset": self.offset})
                for item in updates.get("result", []):
                    logging.info("received update %s", item.get("update_id"))
                    self.offset = item["update_id"] + 1
                    message = item.get("message") or item.get("edited_message")
                    if not message:
                        continue
                    chat = message["chat"]["id"]
                    text = message.get("text", "")
                    if not self.auth.is_authorized(chat):
                        logging.info("authentication attempt from %s", chat)
                        if self.auth.authorize(chat, text.strip()):
                            self.delete_message(chat, message["message_id"])
                            self.send_menu(chat, "Access granted.")
                        else:
                            self.send_message(chat, "Please enter the access password.")
                        continue
                    logging.info("command from %s: %s", chat, text)
                    if text.strip().startswith("/"):
                        response = self.handle(chat, text)
                    else:
                        response = self.handle_button(chat, text)
                    if text.strip().lower() in ("/start", "/help"):
                        self.send_menu(chat, response)
                    else:
                        self.send_message(chat, response)
            except error.URLError:
                logging.exception("telegram poll failed")
                time.sleep(2)
            except Exception:
                logging.exception("telegram loop failed")
                time.sleep(2)


def main() -> int:
    logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(message)s")
    token = os.environ["TELEGRAM_BOT_TOKEN"]
    auth = AuthStore(
        os.environ["FAN_BOT_PASSWORD"],
        os.environ.get(
            "FAN_BOT_AUTH_FILE", "/home/pi/fan-bot-authorized-chat-ids.json"
        ),
    )
    config = FanConfig()
    fan = FanState(config)
    bot = TelegramBot(token, auth, fan)

    t1 = threading.Thread(target=fan.loop, daemon=True)
    t2 = threading.Thread(target=bot.run, daemon=True)
    t3 = threading.Thread(target=bot.cent_monitor_loop, daemon=True)
    t1.start()
    t2.start()
    t3.start()

    try:
        while True:
            time.sleep(1)
    except KeyboardInterrupt:
        fan.running = False
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
