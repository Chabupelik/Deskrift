from __future__ import annotations

import json
import logging
import time
from typing import Annotated

from fastapi import Depends, WebSocket, WebSocketDisconnect

from app.schemas.stream import WSBrowserSession
from app.services.auth_service import AuthService, AuthSrv
from app.websocket.manager import ConnectionManager, manager

logger = logging.getLogger(__name__)


class StreamService:
    def __init__(
        self,
        conn_manager: ConnectionManager,
        auth_service: AuthService,
    ) -> None:
        self.manager = conn_manager
        self.auth_service = auth_service
        self._last_keyframe_req = 0.0

    async def handle_pc_stream(self, websocket: WebSocket) -> None:
        await self.manager.connect_pc(websocket)
        if self.manager.browser_online:
            await self.manager.send_text_to_pc(json.dumps({"type": "start_stream"}))
            await self.manager.send_text_to_browser(
                json.dumps({"type": "pc_status", "online": True})
            )
        else:
            await self.manager.send_text_to_pc(json.dumps({"type": "stop_stream"}))

        try:
            while True:
                msg = await websocket.receive()
                if msg.get("type") == "websocket.disconnect":
                    logger.info("PC websocket disconnected: code=%s", msg.get("code"))
                    break
                if msg.get("bytes"):
                    accepted = await self.manager.send_to_browser(msg["bytes"])
                    if not accepted:
                        now = time.monotonic()
                        if now - self._last_keyframe_req >= 1.0:
                            self._last_keyframe_req = now
                            await self.manager.send_text_to_pc(
                                json.dumps({"type": "request_keyframe"})
                            )
                elif msg.get("text"):
                    await self.manager.send_text_to_browser(msg["text"])
        except WebSocketDisconnect as exc:
            logger.info("PC websocket disconnected: code=%s", exc.code)
        except Exception as exc:
            logger.exception("Unexpected error in PC websocket: %s", exc)
        finally:
            self.manager.disconnect_pc(websocket)
            if not self.manager.pc_online and self.manager.browser_online:
                await self.manager.send_text_to_browser(
                    json.dumps({"type": "pc_status", "online": False})
                )

    async def handle_browser_stream(
        self,
        websocket: WebSocket,
        session: WSBrowserSession,
    ) -> None:
        await self.manager.connect_browser(websocket, token=session.token)
        if self.manager.pc_online:
            await self.manager.send_text_to_browser(
                json.dumps({"type": "pc_status", "online": True})
            )
            await self.manager.send_text_to_pc(json.dumps({"type": "start_stream"}))
        else:
            await self.manager.send_text_to_browser(
                json.dumps({"type": "pc_status", "online": False})
            )

        try:
            while True:
                data = await websocket.receive_text()
                if self.manager.pc_online:
                    await self.manager.send_text_to_pc(data)
        except WebSocketDisconnect as exc:
            logger.info(
                "Browser websocket disconnected: code=%s, user=%s",
                exc.code,
                session.telegram_id,
            )
        except Exception as exc:
            logger.exception(
                "Unexpected error in browser websocket for user %s: %s",
                session.telegram_id,
                exc,
            )
        finally:
            self.manager.disconnect_browser(websocket)
            if not self.manager.is_token_in_use(session.token):
                await self.auth_service.revoke_token(session.token, session.telegram_id)
            if not self.manager.browser_online and self.manager.pc_online:
                await self.manager.send_text_to_pc(json.dumps({"type": "stop_stream"}))


def get_stream_service(
    auth_service: AuthSrv,
) -> StreamService:
    return StreamService(manager, auth_service)


StreamSrv = Annotated[StreamService, Depends(get_stream_service)]
