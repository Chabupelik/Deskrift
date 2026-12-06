from __future__ import annotations

import asyncio
import logging
import sys
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

import httpx
from fastapi import HTTPException, WebSocketException
from uvicorn.middleware.proxy_headers import ProxyHeadersMiddleware

BACKEND_DIR = Path(__file__).resolve().parents[1]
if str(BACKEND_DIR) not in sys.path:
    sys.path.insert(0, str(BACKEND_DIR))

from app.api.dependencies import (  # noqa: E402
    get_client_ip,
    verify_telegram_webhook_secret,
    verify_ws_pc_token,
)
from app.core.config import Settings  # noqa: E402
from app.core.security import create_jwt, decode_jwt  # noqa: E402
from app.db.redis import get_redis  # noqa: E402
from app.main import app  # noqa: E402
from app.services.stream_service import StreamService  # noqa: E402
from app.websocket.manager import MAX_VIDEO_QUEUE, ConnectionManager  # noqa: E402


class _FakeWebSocket:
    def __init__(self, incoming: list[dict] | None = None) -> None:
        self.accepted = False
        self.closed = False
        self.sent_text: list[str] = []
        self.sent_bytes: list[bytes] = []
        self._incoming = list(incoming or [])

    async def accept(self) -> None:
        self.accepted = True

    async def close(self, code: int = 1000) -> None:
        self.closed = True

    async def send_text(self, data: str) -> None:
        self.sent_text.append(data)

    async def send_bytes(self, data: bytes) -> None:
        self.sent_bytes.append(data)

    async def receive(self) -> dict:
        if self._incoming:
            return self._incoming.pop(0)
        return {"type": "websocket.disconnect", "code": 1000}


class TestConnectionManagerAndStream(unittest.IsolatedAsyncioTestCase):
    async def test_priority_and_drop_until_keyframe(self) -> None:
        mgr = ConnectionManager()
        ws = _FakeWebSocket()
        await mgr.connect_browser(ws, token="tok1")

        # Fill video queue before writer task runs
        for i in range(MAX_VIDEO_QUEUE):
            ok = await mgr.send_to_browser(bytes([0, i]))
            self.assertTrue(ok)

        # Next P-frame triggers droppingUntilKey -> returns False
        ok = await mgr.send_to_browser(bytes([0, 99]))
        self.assertFalse(ok)
        # Subsequent P-frames are silently skipped until keyframe
        self.assertTrue(await mgr.send_to_browser(bytes([0, 100])))

        # Keyframe clears stale queue and resumes
        self.assertTrue(await mgr.send_to_browser(b"\x01keyframe"))
        await mgr.send_text_to_browser('{"type":"cursor","css":"pointer"}')

        await asyncio.sleep(0.02)
        self.assertEqual(ws.sent_text, ['{"type":"cursor","css":"pointer"}'])
        self.assertEqual(ws.sent_bytes, [b"\x01keyframe"])
        await mgr.close_browser()

    async def test_reconnect_does_not_clobber_new_browser(self) -> None:
        mgr = ConnectionManager()
        ws1 = _FakeWebSocket()
        ws2 = _FakeWebSocket()
        await mgr.connect_browser(ws1, token="same-tok")
        await mgr.connect_browser(ws2, token="same-tok")

        self.assertTrue(ws1.closed)
        self.assertFalse(mgr.disconnect_browser(ws1))
        self.assertTrue(mgr.browser_online)
        self.assertTrue(mgr.is_token_in_use("same-tok"))
        await mgr.close_browser()

    async def test_pc_disconnect_message_handled_cleanly(self) -> None:
        mgr = ConnectionManager()
        auth_srv = SimpleNamespace()
        svc = StreamService(mgr, auth_srv)  # type: ignore[arg-type]
        pc_ws = _FakeWebSocket(
            incoming=[{"type": "websocket.disconnect", "code": 1000}]
        )
        await svc.handle_pc_stream(pc_ws)  # type: ignore[arg-type]
        self.assertFalse(mgr.pc_online)

    async def test_pc_video_overflow_requests_keyframe_and_handoff(self) -> None:
        mgr = ConnectionManager()
        auth_srv = SimpleNamespace()
        svc = StreamService(mgr, auth_srv)  # type: ignore[arg-type]

        browser_ws = _FakeWebSocket()
        await mgr.connect_browser(browser_ws, token="tok-overflow")

        old_pc = _FakeWebSocket()
        await mgr.connect_pc(old_pc)  # type: ignore[arg-type]

        frames = [{"bytes": bytes([0, i])} for i in range(MAX_VIDEO_QUEUE + 1)]
        frames.append({"type": "websocket.disconnect", "code": 1000})
        new_pc = _FakeWebSocket(incoming=frames)
        await svc.handle_pc_stream(new_pc)  # type: ignore[arg-type]
        await asyncio.sleep(0)

        self.assertTrue(old_pc.closed)
        self.assertIn('{"type": "start_stream"}', new_pc.sent_text)
        self.assertIn('{"type": "request_keyframe"}', new_pc.sent_text)
        await mgr.close_browser()


class TestSecurityChecks(unittest.TestCase):
    def test_get_client_ip_rejects_spoofing_from_public_peer(self) -> None:
        req = SimpleNamespace(
            client=SimpleNamespace(host="198.51.100.10"),
            headers={
                "cf-connecting-ip": "1.2.3.4",
                "x-real-ip": "5.6.7.8",
                "x-forwarded-for": "9.9.9.9",
            },
        )
        self.assertEqual(get_client_ip(req), "198.51.100.10")  # type: ignore[arg-type]

    def test_get_client_ip_trusts_local_nginx_real_ip(self) -> None:
        req = SimpleNamespace(
            client=SimpleNamespace(host="127.0.0.1"),
            headers={
                "cf-connecting-ip": "1.2.3.4",
                "x-real-ip": "203.0.113.42",
            },
        )
        self.assertEqual(get_client_ip(req), "203.0.113.42")  # type: ignore[arg-type]

    def test_empty_secrets_fail_closed(self) -> None:
        empty_settings = Settings(
            telegram_webhook_secret="",
            pc_secret="",
            jwt_secret="",
            allowed_telegram_id=123,
        )
        with patch("app.api.dependencies.get_settings", return_value=empty_settings):
            with self.assertRaises(HTTPException):
                verify_telegram_webhook_secret(None)
            with self.assertRaises(WebSocketException):
                verify_ws_pc_token("")

        with patch("app.core.security.get_settings", return_value=empty_settings):
            with self.assertRaises(ValueError):
                create_jwt(123)
            self.assertIsNone(decode_jwt("anything"))


class _FakeRedis:
    def __init__(self, *, healthy: bool = True) -> None:
        self.healthy = healthy
        self.ping_calls = 0

    async def ping(self) -> bool:
        self.ping_calls += 1
        if not self.healthy:
            raise ConnectionError("Redis unavailable")
        return True


def _build_asgi_app(
    client_addr: tuple[str, int] | None,
    *,
    with_proxy_middleware: bool = False,
):
    target_app = (
        ProxyHeadersMiddleware(app, trusted_hosts="*") if with_proxy_middleware else app
    )

    async def wrapper(scope, receive, send) -> None:
        patched_scope = dict(scope)
        patched_scope["client"] = client_addr
        await target_app(patched_scope, receive, send)

    return wrapper


class TestInternalProbesAndLogging(unittest.IsolatedAsyncioTestCase):
    async def asyncTearDown(self) -> None:
        app.dependency_overrides.clear()

    def _client(
        self,
        client_addr: tuple[str, int] | None,
        *,
        with_proxy_middleware: bool = False,
    ) -> httpx.AsyncClient:
        asgi_app = _build_asgi_app(
            client_addr, with_proxy_middleware=with_proxy_middleware
        )
        transport = httpx.ASGITransport(app=asgi_app)
        return httpx.AsyncClient(transport=transport, base_url="http://testserver")

    async def test_internal_peers_allowed_on_health_and_ready(self) -> None:
        fake_redis = _FakeRedis(healthy=True)
        app.dependency_overrides[get_redis] = lambda: fake_redis

        internal_peers = (
            ("127.0.0.1", 50000),
            ("::1", 50000),
            ("::ffff:127.0.0.1", 50000),
            ("172.18.0.1", 50000),
            ("10.0.0.5", 50000),
            ("192.168.1.20", 50000),
        )
        for peer in internal_peers:
            with self.subTest(peer=peer):
                async with self._client(peer) as client:
                    health_res = await client.get("/health")
                    self.assertEqual(health_res.status_code, 200)
                    self.assertEqual(
                        health_res.json(),
                        {"status": "ok", "data": {"message": "API is alive"}},
                    )

                    ready_res = await client.get("/ready")
                    self.assertEqual(ready_res.status_code, 200)
                    self.assertEqual(
                        ready_res.json(),
                        {"status": "ok", "data": {"redis": "connected"}},
                    )
        self.assertEqual(fake_redis.ping_calls, len(internal_peers))

    async def test_external_and_invalid_peers_forbidden(self) -> None:
        fake_redis = _FakeRedis(healthy=True)
        app.dependency_overrides[get_redis] = lambda: fake_redis

        blocked_peers: tuple[tuple[str, int] | None, ...] = (
            ("203.0.113.42", 50000),
            ("198.51.100.10", 50000),
            ("::ffff:203.0.113.42", 50000),
            ("testclient", 50000),
            None,
        )
        for peer in blocked_peers:
            with self.subTest(peer=peer):
                async with self._client(peer) as client:
                    for path in ("/health", "/ready"):
                        res = await client.get(path)
                        self.assertEqual(res.status_code, 403)
        self.assertEqual(fake_redis.ping_calls, 0)

    async def test_proxied_requests_forbidden_even_from_local_peer(self) -> None:
        fake_redis = _FakeRedis(healthy=True)
        app.dependency_overrides[get_redis] = lambda: fake_redis

        proxy_headers_cases = (
            {"X-Real-IP": "203.0.113.42"},
            {"X-Real-IP": "127.0.0.1"},
            {"X-Forwarded-For": "203.0.113.42"},
            {"X-Forwarded-For": "127.0.0.1, 203.0.113.42"},
            {"X-Forwarded-For": "127.0.0.1"},
            {"Forwarded": "for=203.0.113.42"},
            {"CF-Connecting-IP": "203.0.113.42"},
            {"True-Client-IP": "203.0.113.42"},
            {"X-Forwarded-Host": "deskrift.example.com"},
            {"X-Forwarded-Proto": "https"},
        )
        for use_proxy_mw in (False, True):
            async with self._client(
                ("127.0.0.1", 50000), with_proxy_middleware=use_proxy_mw
            ) as client:
                for headers in proxy_headers_cases:
                    with self.subTest(use_proxy_mw=use_proxy_mw, headers=headers):
                        for path in ("/health", "/ready"):
                            res = await client.get(path, headers=headers)
                            self.assertEqual(res.status_code, 403)
        self.assertEqual(fake_redis.ping_calls, 0)

    async def test_ready_returns_503_when_redis_unavailable(self) -> None:
        app.dependency_overrides[get_redis] = lambda: _FakeRedis(healthy=False)
        async with self._client(("127.0.0.1", 50000)) as client:
            with self.assertLogs("deskrift_api", level="ERROR") as logs:
                res = await client.get("/ready")
        self.assertEqual(res.status_code, 503)
        self.assertTrue(any("READY CHECK FAILED" in msg for msg in logs.output))

    async def test_legacy_ping_removed(self) -> None:
        async with self._client(("127.0.0.1", 50000)) as client:
            res = await client.get("/api/ping")
        self.assertEqual(res.status_code, 404)

    async def test_probe_logs_suppressed_only_on_success(self) -> None:
        app.dependency_overrides[get_redis] = lambda: _FakeRedis(healthy=True)
        async with self._client(("127.0.0.1", 50000)) as local_client:
            with self.assertNoLogs("deskrift_api", level="INFO"):
                self.assertEqual((await local_client.get("/health")).status_code, 200)
                self.assertEqual((await local_client.get("/ready")).status_code, 200)

        async with self._client(("203.0.113.42", 50000)) as ext_client:
            with self.assertLogs("deskrift_api", level="INFO") as ext_logs:
                self.assertEqual((await ext_client.get("/health")).status_code, 403)
                self.assertEqual((await ext_client.get("/ready")).status_code, 403)
        self.assertEqual(len(ext_logs.output), 2)
        self.assertIn('"GET /health" 403', ext_logs.output[0])
        self.assertIn('"GET /ready" 403', ext_logs.output[1])

        uvicorn_access = logging.getLogger("uvicorn.access")
        with self.assertNoLogs("uvicorn.access", level="INFO"):
            uvicorn_access.info(
                '%s - "%s %s HTTP/%s" %d',
                "127.0.0.1:1234",
                "GET",
                "/health",
                "1.1",
                200,
            )
            uvicorn_access.info(
                '%s - "%s %s HTTP/%s" %d',
                "127.0.0.1:1234",
                "GET",
                "/ready?probe=1",
                "1.1",
                200,
            )

        with self.assertLogs("uvicorn.access", level="INFO") as access_logs:
            uvicorn_access.info(
                '%s - "%s %s HTTP/%s" %d',
                "203.0.113.42:1234",
                "GET",
                "/health",
                "1.1",
                403,
            )
            uvicorn_access.info(
                '%s - "%s %s HTTP/%s" %d', "127.0.0.1:1234", "GET", "/ready", "1.1", 503
            )
            uvicorn_access.info(
                '%s - "%s %s HTTP/%s" %d',
                "203.0.113.42:1234",
                "POST",
                "/api/v1/auth/login",
                "1.1",
                200,
            )
        self.assertEqual(len(access_logs.output), 3)


if __name__ == "__main__":
    unittest.main()
