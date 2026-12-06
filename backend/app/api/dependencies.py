from __future__ import annotations

import hmac
import ipaddress
import logging
from typing import Annotated

from fastapi import (
    Depends,
    Header,
    HTTPException,
    Query,
    Request,
    WebSocketException,
    status,
)
from fastapi.security import HTTPAuthorizationCredentials, HTTPBearer
from starlette.requests import HTTPConnection

from app.core.config import get_settings
from app.core.security import decode_jwt
from app.db.redis import RedisClient
from app.schemas.stream import WSBrowserSession

logger = logging.getLogger(__name__)
bearer = HTTPBearer()


_TRUSTED_PROXY_NETS = (
    ipaddress.ip_network("127.0.0.0/8"),
    ipaddress.ip_network("::1/128"),
    ipaddress.ip_network("10.0.0.0/8"),
    ipaddress.ip_network("172.16.0.0/12"),
    ipaddress.ip_network("192.168.0.0/16"),
    ipaddress.ip_network("fc00::/7"),
)


def _parse_ip(
    host: str | None,
) -> ipaddress.IPv4Address | ipaddress.IPv6Address | None:
    if not host:
        return None
    try:
        ip = ipaddress.ip_address(host.strip())
    except ValueError:
        return None
    if isinstance(ip, ipaddress.IPv6Address) and ip.ipv4_mapped is not None:
        return ip.ipv4_mapped
    return ip


def _is_internal_ip(host: str | None) -> bool:
    ip = _parse_ip(host)
    return ip is not None and any(ip in net for net in _TRUSTED_PROXY_NETS)


def _is_trusted_proxy(host: str) -> bool:
    return _is_internal_ip(host)


_PROXY_FORWARDING_HEADERS = (
    "x-forwarded-for",
    "x-real-ip",
    "forwarded",
    "cf-connecting-ip",
    "true-client-ip",
    "x-forwarded-host",
    "x-forwarded-proto",
)


def verify_internal_access(request: Request) -> None:
    """Allow access only to direct local/internal requests without reverse-proxy headers."""
    peer_host = request.client.host if request.client and request.client.host else ""
    if not _is_internal_ip(peer_host):
        raise HTTPException(
            status_code=status.HTTP_403_FORBIDDEN,
            detail="Forbidden",
        )

    if any(header in request.headers for header in _PROXY_FORWARDING_HEADERS):
        raise HTTPException(
            status_code=status.HTTP_403_FORBIDDEN,
            detail="Forbidden",
        )


InternalAccess = Annotated[None, Depends(verify_internal_access)]


def get_client_ip(request: HTTPConnection) -> str:
    peer_host = request.client.host if request.client and request.client.host else ""

    # Only trust forwarding headers when the direct TCP connection comes from
    # a local/private reverse proxy (e.g. host Nginx or Docker bridge).
    if peer_host and _is_trusted_proxy(peer_host):
        x_real_ip = request.headers.get("x-real-ip")
        if x_real_ip:
            return x_real_ip.strip()

        x_forwarded_for = request.headers.get("x-forwarded-for")
        if x_forwarded_for:
            return x_forwarded_for.split(",")[0].strip()

    if peer_host:
        return peer_host

    return "unknown"


ClientIP = Annotated[str, Depends(get_client_ip)]


async def get_current_user(
    redis: RedisClient,
    credentials: HTTPAuthorizationCredentials = Depends(bearer),
) -> int:
    token = credentials.credentials
    telegram_id = decode_jwt(token)
    if telegram_id is None:
        raise HTTPException(
            status_code=status.HTTP_401_UNAUTHORIZED, detail="Invalid token"
        )
    settings = get_settings()
    if settings.allowed_telegram_id <= 0 or telegram_id != settings.allowed_telegram_id:
        raise HTTPException(
            status_code=status.HTTP_403_FORBIDDEN, detail="Access denied"
        )
    if await redis.get(f"blacklist:{token}"):
        raise HTTPException(
            status_code=status.HTTP_401_UNAUTHORIZED, detail="Token revoked"
        )
    active_token = await redis.get(f"active_session:{telegram_id}")
    if active_token != token:
        raise HTTPException(
            status_code=status.HTTP_401_UNAUTHORIZED, detail="Session expired"
        )
    return telegram_id


CurrentUser = Annotated[int, Depends(get_current_user)]


async def authenticate_ws_browser(
    redis: RedisClient,
    token: str = Query(...),
) -> WSBrowserSession:
    telegram_id = decode_jwt(token)
    if telegram_id is None:
        logger.warning("Browser websocket auth failed: invalid JWT token")
        raise WebSocketException(code=4001, reason="Invalid token")
    settings = get_settings()
    if settings.allowed_telegram_id <= 0 or telegram_id != settings.allowed_telegram_id:
        logger.warning("Browser websocket auth failed: forbidden user %s", telegram_id)
        raise WebSocketException(code=4003, reason="Access denied")
    if await redis.get(f"blacklist:{token}"):
        logger.warning("Browser websocket auth failed: token is blacklisted")
        raise WebSocketException(code=4001, reason="Token revoked")
    active_token = await redis.get(f"active_session:{telegram_id}")
    if active_token != token:
        logger.warning(
            "Browser websocket auth failed: session mismatch or expired for user %s",
            telegram_id,
        )
        raise WebSocketException(code=4001, reason="Session expired")
    return WSBrowserSession(telegram_id=telegram_id, token=token)


WSBrowserAuth = Annotated[WSBrowserSession, Depends(authenticate_ws_browser)]


def verify_ws_pc_token(
    token: str = Query(...),
) -> None:
    settings = get_settings()
    if not settings.pc_secret or not hmac.compare_digest(token, settings.pc_secret):
        logger.warning("PC websocket auth failed: invalid secret")
        raise WebSocketException(code=4001, reason="Invalid secret")


WSPCAuth = Annotated[None, Depends(verify_ws_pc_token)]


def verify_telegram_webhook_secret(
    x_telegram_bot_api_secret_token: Annotated[
        str | None, Header(alias="X-Telegram-Bot-Api-Secret-Token")
    ] = None,
) -> None:
    settings = get_settings()
    if not settings.telegram_webhook_secret or not hmac.compare_digest(
        x_telegram_bot_api_secret_token or "", settings.telegram_webhook_secret
    ):
        raise HTTPException(
            status_code=status.HTTP_403_FORBIDDEN,
            detail="Forbidden",
        )


TelegramWebhookSecret = Annotated[None, Depends(verify_telegram_webhook_secret)]


class RateLimiter:
    def __init__(
        self,
        max_requests: int = 60,
        window_seconds: int = 60,
        detail: str = "Слишком много запросов. Подождите, попробуйте позже.",
    ) -> None:
        self.max_requests = max_requests
        self.window_seconds = window_seconds
        self.detail = detail

    async def __call__(
        self,
        request: Request,
        redis: RedisClient,
    ) -> None:
        ip = get_client_ip(request)
        path = request.url.path
        key = f"rate_limit:{ip}:{path}"

        async with redis.pipeline(transaction=True) as pipe:
            pipe.incr(key)
            pipe.expire(key, self.window_seconds, nx=True)
            res = await pipe.execute()

        current_requests = res[0]

        if current_requests > self.max_requests:
            logger.warning(
                "Rate limit exceeded for IP %s on %s (%s requests)",
                ip,
                path,
                current_requests,
            )
            raise HTTPException(
                status_code=status.HTTP_429_TOO_MANY_REQUESTS,
                detail=self.detail,
            )


rate_limiter = RateLimiter(max_requests=60, window_seconds=60)
RateLimit = Annotated[None, Depends(rate_limiter)]

auth_rate_limiter = RateLimiter(
    max_requests=3,
    window_seconds=900,
    detail="Слишком много попыток входа. Допустимо не более 3 запросов за 15 минут.",
)
AuthRateLimit = Annotated[None, Depends(auth_rate_limiter)]
