from __future__ import annotations

import sys
import unittest
from pathlib import Path
from unittest.mock import AsyncMock

BACKEND_DIR = Path(__file__).resolve().parents[1]
if str(BACKEND_DIR) not in sys.path:
    sys.path.insert(0, str(BACKEND_DIR))

from app.integrations.telegram import (  # noqa: E402
    TelegramClient,
    keyboards,
    notifications,
    telegram_client,
)


class _FakeResponse:
    def __init__(self, data: dict) -> None:
        self._data = data

    def json(self) -> dict:
        return self._data


class TestTelegramIntegration(unittest.IsolatedAsyncioTestCase):
    def test_keyboards_match_callback_prefixes(self) -> None:
        login_kb = keyboards.login_request_keyboard("req123")
        buttons = login_kb["inline_keyboard"][0]
        self.assertEqual(buttons[0]["callback_data"], "approve:req123")
        self.assertEqual(buttons[1]["callback_data"], "reject:req123")

        revoke_kb = keyboards.revoke_session_keyboard(42)
        self.assertEqual(
            revoke_kb["inline_keyboard"][0][0]["callback_data"],
            "revoke:42",
        )
        self.assertEqual(keyboards.empty_keyboard(), {"inline_keyboard": []})

    async def test_client_send_message_and_empty_token(self) -> None:
        client = TelegramClient(token="bot-token")
        client._client.post = AsyncMock(  # type: ignore[method-assign]
            return_value=_FakeResponse({"ok": True, "result": {"message_id": 77}})
        )
        msg_id = await client.send_message(100, "<b>hi</b>")
        self.assertEqual(msg_id, 77)
        await client.close()

        empty_client = TelegramClient(token="")
        empty_client._client.post = AsyncMock()  # type: ignore[method-assign]
        self.assertIsNone(await empty_client.send_message(100, "hi"))
        empty_client._client.post.assert_not_called()
        await empty_client.close()

    async def test_notifications_escape_html_and_use_keyboards(self) -> None:
        fake_client = AsyncMock(spec=TelegramClient)
        fake_client.send_message.return_value = 99

        msg_id = await notifications.send_login_request(
            chat_id=10,
            client_ip="<script>1.2.3.4</script>",
            login_id="id1",
            client=fake_client,
        )
        self.assertEqual(msg_id, 99)
        args, _ = fake_client.send_message.call_args
        self.assertEqual(args[0], 10)
        self.assertIn("&lt;script&gt;1.2.3.4&lt;/script&gt;", args[1])
        self.assertEqual(args[2], keyboards.login_request_keyboard("id1"))

        await notifications.notify_login_approved(10, 99, 555, client=fake_client)
        fake_client.edit_message_text.assert_awaited_with(
            10,
            99,
            "<b>✅ Вход разрешен</b>",
            keyboards.revoke_session_keyboard(555),
        )

        await notifications.notify_login_rejected(10, 99, client=fake_client)
        fake_client.edit_message_text.assert_awaited_with(
            10,
            99,
            "<b>❌ Вход отклонен</b>",
            keyboards.empty_keyboard(),
        )

        await notifications.notify_session_revoked(10, 99, client=fake_client)
        fake_client.edit_message_text.assert_awaited_with(
            10,
            99,
            "<b>🛑 Сессия завершена</b>",
            keyboards.empty_keyboard(),
        )

    def test_package_exports_singleton(self) -> None:
        self.assertIsInstance(telegram_client, TelegramClient)


if __name__ == "__main__":
    unittest.main()
