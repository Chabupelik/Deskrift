from __future__ import annotations

from typing import Any

CALLBACK_APPROVE = "approve:"
CALLBACK_REJECT = "reject:"
CALLBACK_REVOKE = "revoke:"


def login_request_keyboard(login_id: str) -> dict[str, Any]:
    return {
        "inline_keyboard": [
            [
                {
                    "text": "✅ Разрешить",
                    "callback_data": f"{CALLBACK_APPROVE}{login_id}",
                },
                {
                    "text": "❌ Отклонить",
                    "callback_data": f"{CALLBACK_REJECT}{login_id}",
                },
            ]
        ]
    }


def revoke_session_keyboard(telegram_id: int) -> dict[str, Any]:
    return {
        "inline_keyboard": [
            [
                {
                    "text": "🛑 Завершить сессию",
                    "callback_data": f"{CALLBACK_REVOKE}{telegram_id}",
                }
            ]
        ]
    }


def empty_keyboard() -> dict[str, Any]:
    return {"inline_keyboard": []}
