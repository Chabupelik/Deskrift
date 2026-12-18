from __future__ import annotations

import html

from . import keyboards
from .client import TelegramClient, telegram_client


async def send_login_request(
    chat_id: int,
    client_ip: str,
    login_id: str,
    client: TelegramClient = telegram_client,
) -> int | None:
    safe_ip = html.escape(client_ip)
    text = (
        "<b>🔔 Попытка входа в Deskrift</b>\n\n"
        f"<b>IP адрес:</b> <code>{safe_ip}</code>\n\n"
        "Разрешить доступ к рабочему столу?"
    )
    return await client.send_message(
        chat_id,
        text,
        keyboards.login_request_keyboard(login_id),
    )


async def notify_login_approved(
    chat_id: int,
    message_id: int,
    telegram_id: int,
    client: TelegramClient = telegram_client,
) -> None:
    await client.edit_message_text(
        chat_id,
        message_id,
        "<b>✅ Вход разрешен</b>",
        keyboards.revoke_session_keyboard(telegram_id),
    )


async def notify_login_rejected(
    chat_id: int,
    message_id: int,
    client: TelegramClient = telegram_client,
) -> None:
    await client.edit_message_text(
        chat_id,
        message_id,
        "<b>❌ Вход отклонен</b>",
        keyboards.empty_keyboard(),
    )


async def notify_session_revoked(
    chat_id: int,
    message_id: int,
    client: TelegramClient = telegram_client,
) -> None:
    await client.edit_message_text(
        chat_id,
        message_id,
        "<b>🛑 Сессия завершена</b>",
        keyboards.empty_keyboard(),
    )
