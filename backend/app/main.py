from __future__ import annotations

import logging
import re
import sys
import time
from contextlib import asynccontextmanager

from fastapi import Depends, FastAPI, Request, Response, status
from fastapi.exceptions import RequestValidationError
from fastapi.middleware.cors import CORSMiddleware
from fastapi.responses import JSONResponse
from pydantic import ValidationError
from starlette.exceptions import HTTPException as StarletteHTTPException

from app.api.dependencies import get_client_ip, verify_internal_access
from app.api.v1 import auth, stream
from app.core.config import get_settings
from app.db.redis import RedisClient, close_redis_pool, get_raw_redis_client
from app.integrations.telegram import telegram_client
from app.schemas.common import ResponseError, ResponseOK

logging.basicConfig(
    level=logging.INFO,
    format="%(asctime)s [%(levelname)s] %(message)s",
    datefmt="%Y-%m-%d %H:%M:%S",
    handlers=[logging.StreamHandler(sys.stdout)],
)
logger = logging.getLogger("deskrift_api")

_SENSITIVE_PARAMS = re.compile(
    r"((?:^|&)(?:token|secret|password|key)=)[^&]*", re.IGNORECASE
)


def _mask_query(query: str) -> str:
    """Replace values of sensitive query parameters with *** in log output."""
    return _SENSITIVE_PARAMS.sub(r"\1***", query)


_SILENT_PROBE_PATHS = frozenset({"/health", "/ready"})


class _HealthProbeAccessFilter(logging.Filter):
    """Drop successful /health and /ready records from uvicorn.access."""

    def filter(self, record: logging.LogRecord) -> bool:
        args = record.args
        if isinstance(args, tuple) and len(args) >= 5:
            raw_path = str(args[2]).split("?", 1)[0]
            if raw_path in _SILENT_PROBE_PATHS:
                try:
                    if int(args[4]) < 400:
                        return False
                except (TypeError, ValueError):
                    pass
        return True


def _install_access_log_filter() -> None:
    access_logger = logging.getLogger("uvicorn.access")
    if not any(
        isinstance(existing, _HealthProbeAccessFilter)
        for existing in access_logger.filters
    ):
        access_logger.addFilter(_HealthProbeAccessFilter())


_install_access_log_filter()


@asynccontextmanager
async def lifespan(app: FastAPI):
    _install_access_log_filter()
    try:
        await get_raw_redis_client().ping()
        logger.info("Redis connection established successfully")
    except Exception as e:
        logger.error("Connection check failed: %s", e)
        sys.exit(1)

    yield

    try:
        await close_redis_pool()
        logger.info("Redis connection closed cleanly")
    except Exception as e:
        logger.error("Error during connection teardown: %s", e)

    try:
        await telegram_client.close()
        logger.info("Telegram HTTP client closed cleanly")
    except Exception as e:
        logger.error("Error closing Telegram HTTP client: %s", e)


settings = get_settings()

app = FastAPI(
    title="Deskrift API",
    version="1.0.0",
    docs_url="/docs" if settings.show_docs else None,
    redoc_url="/redoc" if settings.show_docs else None,
    openapi_url="/openapi.json" if settings.show_docs else None,
    lifespan=lifespan,
)

app.add_middleware(
    CORSMiddleware,
    allow_origins=["*"],
    allow_credentials=False,
    allow_methods=["*"],
    allow_headers=["*"],
)


@app.middleware("http")
async def log_requests_middleware(request: Request, call_next):
    start_time = time.time()
    response: Response = await call_next(request)
    if request.url.path in _SILENT_PROBE_PATHS and response.status_code < 400:
        return response

    process_time_ms = (time.time() - start_time) * 1000
    client_ip = get_client_ip(request)
    url_path = (
        f"{request.url.path}?{_mask_query(request.url.query)}"
        if request.url.query
        else request.url.path
    )

    logger.info(
        '%s - "%s %s" %s (%.2fms)',
        client_ip,
        request.method,
        url_path,
        response.status_code,
        process_time_ms,
    )
    return response


@app.exception_handler(StarletteHTTPException)
async def http_exception_handler(request: Request, exc: StarletteHTTPException):
    return JSONResponse(
        status_code=exc.status_code,
        content=ResponseError(message=exc.detail).model_dump(),
    )


@app.exception_handler(RequestValidationError)
async def validation_exception_handler(request: Request, exc: RequestValidationError):
    errors = [
        f"[{' -> '.join(str(x) for x in e['loc'])}]: {e['msg']}" for e in exc.errors()
    ]
    return JSONResponse(
        status_code=status.HTTP_422_UNPROCESSABLE_ENTITY,
        content=ResponseError(
            message="Ошибка валидации входных данных", details=errors
        ).model_dump(),
    )


@app.exception_handler(ValidationError)
async def pydantic_validation_exception_handler(request: Request, exc: ValidationError):
    errors = [
        f"[{' -> '.join(str(x) for x in e['loc'])}]: {e['msg']}" for e in exc.errors()
    ]
    return JSONResponse(
        status_code=status.HTTP_422_UNPROCESSABLE_ENTITY,
        content=ResponseError(
            message="Ошибка валидации входных данных", details=errors
        ).model_dump(),
    )


@app.exception_handler(Exception)
async def global_exception_handler(request: Request, exc: Exception):
    logger.exception("%s %s: %s", request.method, request.url.path, exc)
    return JSONResponse(
        status_code=status.HTTP_500_INTERNAL_SERVER_ERROR,
        content=ResponseError(
            message="Внутренняя ошибка сервера. Пожалуйста, попробуйте позже."
        ).model_dump(),
    )


@app.get(
    "/health",
    response_model=ResponseOK[dict[str, str]],
    summary="Liveness check",
    dependencies=[Depends(verify_internal_access)],
)
async def health_check():
    return ResponseOK(data={"message": "API is alive"})


@app.get(
    "/ready",
    response_model=ResponseOK[dict[str, str]],
    summary="Readiness check",
    dependencies=[Depends(verify_internal_access)],
)
async def ready_check(
    redis: RedisClient,
):
    try:
        await redis.ping()
        return ResponseOK(data={"redis": "connected"})
    except Exception as e:
        logger.error("[READY CHECK FAILED]: %s", e)
        return JSONResponse(
            status_code=status.HTTP_503_SERVICE_UNAVAILABLE,
            content=ResponseError(
                message="Системы не готовы к работе: Redis недоступен"
            ).model_dump(),
        )


PREFIX = "/api/v1"
app.include_router(auth.router, prefix=PREFIX)
app.include_router(stream.router)
