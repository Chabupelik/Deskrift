from __future__ import annotations

import json
import sys
import unittest
from pathlib import Path
from unittest.mock import patch

import httpx

BACKEND_DIR = Path(__file__).resolve().parents[1]
if str(BACKEND_DIR) not in sys.path:
    sys.path.insert(0, str(BACKEND_DIR))

from app.api.dependencies import rate_limiter  # noqa: E402
from app.core.config import Settings  # noqa: E402
from app.db.redis import get_redis  # noqa: E402
from app.main import app  # noqa: E402
from app.services.auth_service import AuthService, get_auth_service  # noqa: E402


class _FakeRedis:
    def __init__(self, initial: dict[str, str] | None = None) -> None:
        self.store: dict[str, str] = dict(initial or {})
        self.get_sequence: dict[str, list[str | None]] = {}

    async def get(self, key: str) -> str | None:
        seq = self.get_sequence.get(key)
        if seq:
            return seq.pop(0)
        return self.store.get(key)

    async def set(self, key: str, value: str, ex: int | None = None) -> bool:
        self.store[key] = value
        return True

    async def delete(self, *keys: str) -> int:
        deleted = 0
        for key in keys:
            if key in self.store:
                del self.store[key]
                deleted += 1
        return deleted


class TestAuthServiceSSE(unittest.IsolatedAsyncioTestCase):
    async def test_iter_login_status_pending_then_approved(self) -> None:
        fake_redis = _FakeRedis(
            {
                "login_request:abc": "approved",
                "login_ip:abc": "127.0.0.1",
                "pending_login_request:127.0.0.1": "abc",
            }
        )
        fake_redis.get_sequence["login_request:abc"] = ["pending", "approved"]
        settings = Settings(
            allowed_telegram_id=123456,
            jwt_secret="test-jwt-secret-key-at-least-32-bytes!",
        )
        service = AuthService(fake_redis, settings)  # type: ignore[arg-type]

        with patch("app.core.security.get_settings", return_value=settings):
            events = [
                ev
                async for ev in service.iter_login_status(
                    "abc", "127.0.0.1", timeout_seconds=5.0, poll_interval=0.0
                )
            ]

        self.assertEqual([e.status for e in events], ["pending", "approved"])
        self.assertIsNotNone(events[1].access_token)
        self.assertEqual(events[1].token_type, "bearer")
        self.assertNotIn("login_request:abc", fake_redis.store)

    async def test_iter_login_status_missing_key_yields_expired(self) -> None:
        fake_redis = _FakeRedis()
        service = AuthService(fake_redis, Settings())  # type: ignore[arg-type]

        events = [
            ev
            async for ev in service.iter_login_status(
                "missing", "127.0.0.1", timeout_seconds=5.0, poll_interval=0.0
            )
        ]

        self.assertEqual(len(events), 1)
        self.assertEqual(events[0].status, "expired")

    async def test_iter_login_status_timeout_yields_expired(self) -> None:
        fake_redis = _FakeRedis({"login_request:abc": "pending"})
        service = AuthService(fake_redis, Settings())  # type: ignore[arg-type]

        events = [
            ev
            async for ev in service.iter_login_status(
                "abc", "127.0.0.1", timeout_seconds=0.0, poll_interval=0.0
            )
        ]

        self.assertEqual(len(events), 1)
        self.assertEqual(events[0].status, "expired")

    async def test_login_status_events_http_sse_endpoint(self) -> None:
        fake_redis = _FakeRedis({"login_request:xyz": "rejected"})
        fake_redis.get_sequence["login_request:xyz"] = ["pending", "rejected"]
        service = AuthService(fake_redis, Settings())  # type: ignore[arg-type]

        async def _no_rate_limit() -> None:
            return None

        app.dependency_overrides[get_redis] = lambda: fake_redis
        app.dependency_overrides[get_auth_service] = lambda: service
        app.dependency_overrides[rate_limiter] = _no_rate_limit
        try:
            with patch("app.services.auth_service.asyncio.sleep", return_value=None):
                transport = httpx.ASGITransport(app=app)
                async with httpx.AsyncClient(
                    transport=transport, base_url="http://testserver"
                ) as client:
                    resp = await client.get("/api/v1/auth/login/xyz/events")

            self.assertEqual(resp.status_code, 200)
            self.assertTrue(
                resp.headers["content-type"].startswith("text/event-stream")
            )
            lines = [
                json.loads(line.removeprefix("data: "))
                for line in resp.text.splitlines()
                if line.startswith("data: ")
            ]
            self.assertEqual(
                [item["status"] for item in lines], ["pending", "rejected"]
            )
        finally:
            app.dependency_overrides.clear()


if __name__ == "__main__":
    unittest.main()
