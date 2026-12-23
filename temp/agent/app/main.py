"""Точка входа agent-контейнера: health-сервер + Telegram polling.
СОХРАНИ КАК agent/app/main.py"""
import logging

from app.health import start_health_server, mark_ready
from app.telegram_bot import build_application
from app.db import check_connection

logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(name)s: %(message)s")
logger = logging.getLogger("hermes.main")


def main():
    start_health_server(8000)
    if not check_connection():
        logger.warning("Postgres недоступен на старте — health check будет 'starting' до восстановления связи.")
    application = build_application()
    mark_ready()
    logger.info("Hermes agent started, polling Telegram...")
    application.run_polling(allowed_updates=["message"])


if __name__ == "__main__":
    main()
