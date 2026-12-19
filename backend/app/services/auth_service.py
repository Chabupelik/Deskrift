from __future__ import annotations

import asyncio
import logging
import uuid
from collections.abc import AsyncGenerator
from typing import Annotated

import redis.asyncio as aioredis
from fastapi import Depends, HTTPException, status

from app.core.config import Settings, get_settings
from app.core.security import create_jwt
from app.db.redis import RedisClient
from app.integrations.telegram import keyboards, notifications, telegram_client
from app.schemas.auth import LoginCheckResponse, LoginInitResponse
from app.schemas.telegram import TelegramUpdate
from app.websocket.manager import manager

logger = logging.getLogger(__name__)


class AuthService:
    def __init__(
        self,
        redis: aioredis.Redis,
        settings: Settings | None = None,
    ) -> None:
        self.redis = redis
        self.settings = settings or get_settings()

    async def request_login(self, client_ip: str) -> LoginInitResponse:
        pending_key = f"pending_login_request:{client_ip}"
        active_request = await self.redis.get(pending_key)
        if active_request:
            raise HTTPException(
                status_code=status.HTTP_409_CONFLICT,
                detail="Запрос на вход уже ожидает подтверждения в Telegram",
            )

        login_id = uuid.uuid4().hex
        expires_in = 120
        await self.redis.set(f"login_request:{login_id}", "pending", ex=expires_in)
        await self.redis.set(f"login_ip:{login_id}", client_ip, ex=expires_in)
        await self.redis.set(pending_key, login_id, ex=expires_in)

        await notifications.send_login_request(
            chat_id=self.settings.allowed_telegram_id,
            client_ip=client_ip,
            login_id=login_id,
        )

        return LoginInitResponse(login_id=login_id, expires_in=expires_in)

    async def _clear_pending_for_login(self, login_id: str) -> str | None:
        raw_ip = await self.redis.get(f"login_ip:{login_id}")
        if not raw_ip:
            return None
        login_ip = raw_ip.decode("utf-8") if isinstance(raw_ip, bytes) else str(raw_ip)
        await self.redis.delete(f"pending_login_request:{login_ip}")
        return login_ip

    async def check_login(self, login_id: str, client_ip: str | None = None) -> LoginCheckResponse:
        status_val = await self.redis.get(f"login_request:{login_id}")
        if status_val is None:
            return LoginCheckResponse(status="expired")

        if status_val == "approved":
            consumed = await self.redis.delete(f"login_request:{login_id}")
            if consumed == 0:
                return LoginCheckResponse(status="expired")

            login_ip = await self._clear_pending_for_login(login_id)
            ips_to_clear = {ip for ip in (login_ip, client_ip) if ip}
            for ip in ips_to_clear:
                await self.redis.delete(f"rate_limit:{ip}:/api/v1/auth/login")
            await self.redis.delete(f"login_ip:{login_id}")
            token = create_jwt(self.settings.allowed_telegram_id)
            await self.redis.set(
                f"active_session:{self.settings.allowed_telegram_id}",
                token,
                ex=self.settings.jwt_expire_minutes * 60,
            )
            return LoginCheckResponse(
                status="approved",
                access_token=token,
                token_type="bearer",  # noqa: S106
            )

        if status_val == "rejected":
            await self._clear_pending_for_login(login_id)
            await self.redis.delete(f"login_ip:{login_id}")
            await self.redis.delete(f"login_request:{login_id}")
            return LoginCheckResponse(status="rejected")

        return LoginCheckResponse(status="pending")

    async def iter_login_status(
        self,
        login_id: str,
        client_ip: str | None = None,
        *,
        timeout_seconds: float = 125.0,
        poll_interval: float = 0.5,
    ) -> AsyncGenerator[LoginCheckResponse, None]:
        loop = asyncio.get_running_loop()
        deadline = loop.time() + timeout_seconds

        while loop.time() < deadline:
            raw = await self.redis.get(f"login_request:{login_id}")

            if raw is None:
                yield LoginCheckResponse(status="expired")
                return

            if raw in ("approved", "rejected"):
                yield await self.check_login(login_id, client_ip)
                return

            yield LoginCheckResponse(status="pending")
            await asyncio.sleep(poll_interval)

        yield LoginCheckResponse(status="expired")

    async def revoke_token(self, token: str, telegram_id: int) -> None:
        await self.redis.set(f"blacklist:{token}", "1", ex=self.settings.jwt_expire_minutes * 60)
        current_active = await self.redis.get(f"active_session:{telegram_id}")
        if current_active == token:
            await self.redis.delete(f"active_session:{telegram_id}")

    async def process_webhook(self, update: TelegramUpdate) -> None:
        if not update.callback_query:
            return

        cq = update.callback_query
        if (
            self.settings.allowed_telegram_id <= 0
            or cq.from_user.id != self.settings.allowed_telegram_id
        ):
            await telegram_client.answer_callback_query(
                callback_query_id=cq.id,
                text="Доступ запрещен",
            )
            return

        if not cq.data:
            return

        chat_id = cq.message.chat.id if cq.message else self.settings.allowed_telegram_id
        message_id = cq.message.message_id if cq.message else None

        if cq.data.startswith(keyboards.CALLBACK_APPROVE):
            login_id = cq.data.removeprefix(keyboards.CALLBACK_APPROVE)
            current_status = await self.redis.get(f"login_request:{login_id}")
            if current_status == "pending":
                await self.redis.set(f"login_request:{login_id}", "approved", ex=120)
                await self._clear_pending_for_login(login_id)
                await telegram_client.answer_callback_query(
                    callback_query_id=cq.id,
                    text="Вход разрешен",
                )
                if message_id:
                    await notifications.notify_login_approved(
                        chat_id=chat_id,
                        message_id=message_id,
                        telegram_id=self.settings.allowed_telegram_id,
                    )
            else:
                await telegram_client.answer_callback_query(
                    callback_query_id=cq.id,
                    text="Запрос устарел или уже обработан",
                )

        elif cq.data.startswith(keyboards.CALLBACK_REJECT):
            login_id = cq.data.removeprefix(keyboards.CALLBACK_REJECT)
            await self.redis.set(f"login_request:{login_id}", "rejected", ex=60)
            await self._clear_pending_for_login(login_id)
            await telegram_client.answer_callback_query(
                callback_query_id=cq.id,
                text="Вход отклонен",
            )
            if message_id:
                await notifications.notify_login_rejected(
                    chat_id=chat_id,
                    message_id=message_id,
                )

        elif cq.data.startswith(keyboards.CALLBACK_REVOKE):
            try:
                user_id = int(cq.data.removeprefix(keyboards.CALLBACK_REVOKE))
            except ValueError:
                return
            raw_token = await self.redis.get(f"active_session:{user_id}")
            if raw_token:
                token = (
                    raw_token.decode("utf-8") if isinstance(raw_token, bytes) else str(raw_token)
                )
                await self.revoke_token(token, user_id)
            else:
                await self.redis.delete(f"active_session:{user_id}")
            await manager.close_browser()
            await telegram_client.answer_callback_query(
                callback_query_id=cq.id,
                text="Сессия завершена",
            )
            if message_id:
                await notifications.notify_session_revoked(
                    chat_id=chat_id,
                    message_id=message_id,
                )


def get_auth_service(
    redis: RedisClient,
) -> AuthService:
    return AuthService(redis, get_settings())


AuthSrv = Annotated[AuthService, Depends(get_auth_service)]
