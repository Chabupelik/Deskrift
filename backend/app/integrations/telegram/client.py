from __future__ import annotations

import logging
from typing import Any

import httpx

from app.core.config import get_settings

logger = logging.getLogger(__name__)


class TelegramClient:
    def __init__(self, token: str | None = None) -> None:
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
            logger.error("Telegram %s error: %s", method, e)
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
