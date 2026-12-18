from __future__ import annotations

import logging
import re
from typing import Any

import httpx

from app.core.config import get_settings

logger = logging.getLogger(__name__)

_TELEGRAM_BOT_URL = re.compile(r"(https://api\.telegram\.org/bot)[^/\s'\"]+")


class _TelegramTokenRedactor(logging.Filter):
    def filter(self, record: logging.LogRecord) -> bool:
        rendered = record.getMessage()
        if "api.telegram.org/bot" in rendered:
            record.msg = _TELEGRAM_BOT_URL.sub(r"\1***", rendered)
            record.args = None
        return True


def _install_token_redactor() -> None:
    redactor = _TelegramTokenRedactor()
    for logger_name in ("httpx", "httpcore"):
        transport_logger = logging.getLogger(logger_name)
        if not any(
            isinstance(f, _TelegramTokenRedactor) for f in transport_logger.filters
        ):
            transport_logger.addFilter(redactor)
    for handler in logging.getLogger().handlers:
        if not any(isinstance(f, _TelegramTokenRedactor) for f in handler.filters):
            handler.addFilter(redactor)


_install_token_redactor()


class TelegramClient:
    def __init__(self, token: str | None = None) -> None:
        _install_token_redactor()
        self.token = token or get_settings().telegram_bot_token
        self.base_url = f"https://api.telegram.org/bot{self.token}"
        self._client = httpx.AsyncClient(timeout=5.0)

    async def close(self) -> None:
        await self._client.aclose()

    async def _post(
        self, method: str, payload: dict[str, Any]
    ) -> dict[str, Any] | None:
        if not self.token:
            return None

        url = f"{self.base_url}/{method}"
        try:
            res = await self._client.post(url, json=payload)
            data: dict[str, Any] = res.json()
            if data.get("ok"):
                return data
            logger.error("Telegram %s failed: %s", method, data)
        except Exception as e:
            detail = str(e).replace(self.token, "***") if self.token else str(e)
            logger.error("Telegram %s error: %s", method, detail)
        return None

    async def send_message(
        self,
        chat_id: int,
        text: str,
        reply_markup: dict[str, Any] | None = None,
    ) -> int | None:
        payload: dict[str, Any] = {
            "chat_id": chat_id,
            "text": text,
            "parse_mode": "HTML",
        }
        if reply_markup:
            payload["reply_markup"] = reply_markup

        data = await self._post("sendMessage", payload)
        if not data:
            return None
        result = data.get("result")
        if isinstance(result, dict):
            msg_id = result.get("message_id")
            return msg_id if isinstance(msg_id, int) else None
        return None

    async def edit_message_text(
        self,
        chat_id: int,
        message_id: int,
        text: str,
        reply_markup: dict[str, Any] | None = None,
    ) -> None:
        payload: dict[str, Any] = {
            "chat_id": chat_id,
            "message_id": message_id,
            "text": text,
            "parse_mode": "HTML",
        }
        if reply_markup is not None:
            payload["reply_markup"] = reply_markup

        await self._post("editMessageText", payload)

    async def answer_callback_query(
        self,
        callback_query_id: str,
        text: str | None = None,
    ) -> None:
        payload: dict[str, Any] = {
            "callback_query_id": callback_query_id,
        }
        if text:
            payload["text"] = text

        await self._post("answerCallbackQuery", payload)


telegram_client = TelegramClient()
