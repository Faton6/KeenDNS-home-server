"""Домашний менеджер (Telegram-бот): статусы, health, бэкапы, обновления, метрики.

Работает на Linux-сервере (Debian) через `docker compose`, на Windows — через
`robocopy` (совместимость сохранена). Все команды доступны только владельцу:
TELEGRAM_CHAT_ID (чужой чат игнорируется).
"""

import asyncio
import logging.handlers
import os
import shutil
import subprocess
import sys
import threading
import time

import psutil
import requests
import schedule
from dotenv import load_dotenv
from telegram import Update
from telegram.ext import ApplicationBuilder, CommandHandler, ContextTypes

BASE_DIR = os.path.dirname(os.path.abspath(__file__))
load_dotenv(os.path.join(BASE_DIR, ".env"))

# Настройки Telegram
TELEGRAM_TOKEN = os.getenv("TELEGRAM_TOKEN")
TELEGRAM_CHAT_ID = (os.getenv("TELEGRAM_CHAT_ID") or "").strip()
# Прокси для Telegram API (если сервер не ходит в api.telegram.org напрямую), socks5:// или http://
TELEGRAM_PROXY = (os.getenv("TELEGRAM_PROXY") or "").strip()

GPU_LOAD_THRESHOLD = int(os.getenv("GPU_LOAD_THRESHOLD", "50"))
CHECK_INTERVAL = int(os.getenv("CHECK_INTERVAL", "10"))
SCHEDULED_BACKUP = os.getenv("MANAGER_SCHEDULED_BACKUP", "0") == "1"
SCHEDULED_UPDATES = os.getenv("MANAGER_SCHEDULED_UPDATES", "0") == "1"
STARTUP_UP = os.getenv("MANAGER_STARTUP_UP", "0") == "1"

# Настройка логирования с ротацией (+ журнал systemd)
logger = logging.getLogger("DockerManager")
logger.setLevel(logging.INFO)
_formatter = logging.Formatter("%(asctime)s - %(levelname)s - %(message)s")
_file_handler = logging.handlers.RotatingFileHandler(
    os.path.join(BASE_DIR, "manager.log"), maxBytes=5 * 1024 * 1024, backupCount=3
)
_file_handler.setFormatter(_formatter)
logger.addHandler(_file_handler)
_stream_handler = logging.StreamHandler(sys.stdout)
_stream_handler.setFormatter(_formatter)
logger.addHandler(_stream_handler)

# Логи самого Telegram-клиента (запуск polling, ошибки) — тоже в journald
logging.getLogger("telegram").setLevel(logging.INFO)
_tg_handler = logging.StreamHandler(sys.stdout)
_tg_handler.setFormatter(_formatter)
logging.getLogger("telegram").addHandler(_tg_handler)


def send_telegram(msg: str):
    """Отправляет сообщение владельцу в Telegram."""
    if TELEGRAM_TOKEN and TELEGRAM_CHAT_ID:
        try:
            proxies = {"http": TELEGRAM_PROXY, "https": TELEGRAM_PROXY} if TELEGRAM_PROXY else None
            requests.post(
                f"https://api.telegram.org/bot{TELEGRAM_TOKEN}/sendMessage",
                data={"chat_id": TELEGRAM_CHAT_ID, "text": msg},
                proxies=proxies,
                timeout=15,
            )
        except Exception as e:
            logger.error(f"Telegram send error: {e}")


def safe_execute(func, *args, **kwargs):
    """Обёртка для выполнения функций с обработкой исключений."""
    try:
        func(*args, **kwargs)
    except Exception as e:
        logger.error(f"Error in {func.__name__}: {e}", exc_info=True)
        send_telegram(f"Ошибка в {func.__name__}: {e}")


# ======= Docker compose (несколько проектов) =======

def manager_projects() -> list:
    """Группы compose-файлов: каждая группа — отдельный compose-проект.

    MANAGER_PROJECTS="file1:file2;file3" (файлы одной группы — один проект).
    """
    raw = (os.getenv("MANAGER_PROJECTS") or "").strip()
    if raw:
        groups = []
        for group in raw.split(";"):
            files = [path for path in group.split(":") if path and os.path.exists(path)]
            if files:
                groups.append(files)
        return groups
    single = os.getenv("COMPOSE_FILE") or os.path.join(BASE_DIR, "docker-compose.yml")
    return [[single]] if os.path.exists(single) else []


def compose_cmd(files: list, args: list) -> list:
    cmd = ["docker", "compose"]
    for path in files:
        cmd += ["-f", path]
    return cmd + list(args)


def run_compose(args: list, files=None, timeout=1800, notify=True):
    """Выполняет `docker compose <args>` для набора файлов одного проекта."""
    if files is None:
        projects = manager_projects()
        files = projects[0] if projects else []
    if not files:
        logger.error("Не настроены compose-файлы (MANAGER_PROJECTS/COMPOSE_FILE).")
        return None
    cmd = compose_cmd(files, args)
    logger.info("Выполняю: %s", " ".join(cmd))
    try:
        result = subprocess.run(
            cmd, capture_output=True, text=True, timeout=timeout, cwd=os.path.dirname(files[0])
        )
    except Exception as e:
        logger.error("Ошибка выполнения '%s': %s", " ".join(args), e)
        if notify:
            send_telegram(f"Ошибка docker compose {' '.join(args)}: {e}")
        return None
    if result.returncode != 0:
        detail = (result.stderr or result.stdout or "").strip()[-400:]
        logger.error("Команда '%s' вернула %s: %s", " ".join(args), result.returncode, detail)
        if notify:
            send_telegram(f"Ошибка docker compose {' '.join(args)}: {detail}")
    else:
        logger.info("Compose команда '%s' выполнена успешно.", " ".join(args))
    return result


def project_services(files: list) -> list:
    """Список сервисов compose-проекта."""
    try:
        result = subprocess.run(
            compose_cmd(files, ["config", "--services"]),
            capture_output=True, text=True, timeout=60, cwd=os.path.dirname(files[0]),
        )
    except Exception as e:
        logger.error("Ошибка получения списка сервисов: %s", e)
        return []
    if result.returncode != 0:
        logger.error("config --services: %s", (result.stderr or "").strip()[-300:])
        return []
    return [line.strip() for line in result.stdout.splitlines() if line.strip()]


def project_with_service(service: str):
    """Возвращает файлы проекта, в котором объявлен сервис (или None)."""
    for files in manager_projects():
        if service in project_services(files):
            return files
    return None


def docker_available() -> bool:
    """Проверяет доступность Docker."""
    try:
        subprocess.check_output(["docker", "ps"], stderr=subprocess.DEVNULL, timeout=30)
        return True
    except Exception as e:
        logger.error("Docker недоступен: " + str(e))
        send_telegram("Docker недоступен! Проверьте, что служба docker запущена.")
        return False


def docker_containers(service=None) -> list:
    """Контейнеры compose-сервиса (или все) из `docker ps -a`."""
    cmd = ["docker", "ps", "-a", "--format", "{{.Names}}|{{.State}}|{{.Status}}"]
    if service:
        cmd[2:2] = ["--filter", "label=com.docker.compose.service=" + service]
    try:
        result = subprocess.run(cmd, capture_output=True, text=True, timeout=30)
    except Exception as e:
        logger.error("docker ps: %s", e)
        return []
    rows = []
    for line in (result.stdout or "").splitlines():
        parts = line.split("|", 2)
        if len(parts) == 3:
            rows.append({"name": parts[0], "state": parts[1], "status": parts[2]})
    return rows


def is_service_running(service: str) -> bool:
    """Запущен ли сервис (есть running-контейнер с этим compose-сервисом)."""
    return any(c["state"] == "running" for c in docker_containers(service))


def status_all() -> dict:
    """Статус всех сервисов всех compose-проектов."""
    statuses = {}
    for files in manager_projects():
        for svc in project_services(files):
            statuses[svc] = "Running" if is_service_running(svc) else "Stopped"
    return statuses


def containers_up():
    """Поднимает существующие контейнеры всех проектов (без пересоздания)."""
    if docker_available():
        for files in manager_projects():
            run_compose(["up", "-d", "--no-recreate"], files)
    else:
        logger.warning("Контейнеры не поднимаются, т.к. Docker недоступен.")


def containers_stop(service=None):
    """Останавливает сервис (или все сервисы всех проектов)."""
    if not docker_available():
        logger.warning("Невозможно остановить контейнеры, Docker недоступен.")
        return
    if service:
        files = project_with_service(service)
        if files:
            run_compose(["stop", service], files)
        else:
            logger.warning("Сервис %s не найден ни в одном проекте.", service)
            send_telegram(f"Сервис {service} не найден.")
    else:
        for files in manager_projects():
            run_compose(["stop"], files)


def containers_start(service=None):
    """Запускает сервис (или все сервисы всех проектов)."""
    if not docker_available():
        logger.warning("Невозможно запустить контейнеры, Docker недоступен.")
        return
    if service:
        files = project_with_service(service)
        if files:
            run_compose(["start", service], files)
        else:
            logger.warning("Сервис %s не найден ни в одном проекте.", service)
            send_telegram(f"Сервис {service} не найден.")
    else:
        for files in manager_projects():
            run_compose(["start"], files)


def containers_pause():
    """Приостанавливает контейнеры всех проектов."""
    if docker_available():
        for files in manager_projects():
            run_compose(["pause"], files)
    else:
        logger.warning("Невозможно приостановить контейнеры, Docker недоступен.")


def containers_unpause():
    """Возобновляет работу приостановленных контейнеров."""
    if docker_available():
        for files in manager_projects():
            run_compose(["unpause"], files)
    else:
        logger.warning("Невозможно возобновить контейнеры, Docker недоступен.")


def safe_container_update():
    """Обновляет контейнеры: pull + up -d по каждому проекту (без --remove-orphans)."""
    logger.info("Проверка обновлений контейнеров...")
    if not docker_available():
        logger.warning("Обновление контейнеров невозможно, Docker недоступен.")
        return
    for files in manager_projects():
        run_compose(["pull"], files)
        run_compose(["up", "-d"], files)
    logger.info("Контейнеры успешно обновлены.")
    send_telegram("Контейнеры успешно обновлены.")


def make_backup(service=None):
    """Создает резервную копию данных (rsync на Linux, robocopy на Windows)."""
    logger.info("Начинаем резервное копирование...")
    services = [service] if service else []
    if not services:
        for key in os.environ:
            if key.startswith("BACKUP_") and key.endswith("_SRC"):
                svc = key[7:-4]
                services.append(svc.lower())
    for svc in services:
        try:
            src = os.getenv("BACKUP_" + svc.upper() + "_SRC")
            dst = os.getenv("BACKUP_" + svc.upper() + "_DST")
            if not (src and dst):
                logger.info(f"Для сервиса {svc} не найдена конфигурация бэкапа.")
                continue
            os.makedirs(dst, exist_ok=True)
            logger.info(f"Копирование для {svc}: {src} -> {dst}")
            if os.name == "nt":
                # Robocopy exit codes: 0-7 are success/partial success. >=8 is failure.
                result = subprocess.run(f'robocopy "{src}" "{dst}" /E /XO', shell=True)
                code, failed = result.returncode, result.returncode >= 8
            else:
                result = subprocess.run(
                    ["rsync", "-a", "--update", src.rstrip("/") + "/", dst.rstrip("/") + "/"],
                    capture_output=True, text=True, timeout=6 * 3600,
                )
                code, failed = result.returncode, result.returncode != 0
                if failed:
                    logger.error("rsync: %s", (result.stderr or "").strip()[-400:])
            if failed:
                logger.error(f"Бэкап {svc} завершился с ошибкой (код {code})")
                send_telegram(f"Бэкап {svc} завершился с ошибкой (код {code})")
            else:
                logger.info(f"Бэкап {svc} успешно завершен (код {code})")
        except Exception as e:
            logger.error(f"Ошибка при бэкапе {svc}: {e}")
            send_telegram(f"Ошибка при бэкапе {svc}: {e}")
    logger.info("Резервное копирование завершено.")


def health_check(service=None) -> dict:
    """Выполняет health check для сервисов по заданным URL (HEALTH_<SVC>_URL)."""
    services = [service] if service else []
    if not services:
        for key in os.environ:
            if key.startswith("HEALTH_") and key.endswith("_URL"):
                svc = key[7:-4]
                services.append(svc.lower())
    results = {}
    for svc in services:
        url = os.getenv("HEALTH_" + svc.upper() + "_URL")
        if url:
            try:
                response = requests.get(url, timeout=5)
                if response.status_code == 200:
                    results[svc] = "Healthy"
                else:
                    results[svc] = f"Unhealthy (status code {response.status_code})"
            except Exception as e:
                results[svc] = f"Error: {e}"
        else:
            results[svc] = "Health check не настроен."
    return results


def gpu_load_percent():
    """Максимальная загрузка GPU в процентах через nvidia-smi (None — GPU нет)."""
    if not shutil.which("nvidia-smi"):
        return None
    try:
        out = subprocess.check_output(
            ["nvidia-smi", "--query-gpu=utilization.gpu", "--format=csv,noheader,nounits"],
            text=True, timeout=15,
        )
    except Exception as e:
        logger.error("Ошибка проверки загрузки GPU: " + str(e))
        return None
    values = []
    for chunk in out.replace(",", " ").split():
        try:
            values.append(float(chunk))
        except ValueError:
            continue
    return max(values) if values else None


def gpu_under_load() -> bool:
    """Находится ли GPU под высокой нагрузкой."""
    load = gpu_load_percent()
    return load is not None and load >= GPU_LOAD_THRESHOLD


def manage_resources():
    """При высокой загрузке GPU приостанавливает контейнеры и возобновляет после снижения."""
    if not gpu_under_load():
        return
    logger.info("Обнаружена высокая нагрузка GPU, ставим контейнеры на паузу.")
    containers_pause()
    send_telegram("Контейнеры поставлены на паузу (игра запущена).")
    while gpu_under_load():
        time.sleep(CHECK_INTERVAL)
    containers_unpause()
    logger.info("Нагрузка GPU нормализована, контейнеры возобновлены.")
    send_telegram("Контейнеры возобновлены после нормализации GPU нагрузки.")


# ======= Telegram Bot Handlers =======

def async_exception_handler(func):
    """Декоратор обработки исключений в асинхронных Telegram-обработчиках."""
    async def wrapper(update: Update, context: ContextTypes.DEFAULT_TYPE):
        try:
            await func(update, context)
        except Exception as e:
            logger.error(f"Exception in {func.__name__}: {e}", exc_info=True)
            await update.message.reply_text("Произошла ошибка при выполнении команды.")
            send_telegram(f"Exception in {func.__name__}: {e}")
    return wrapper


def owner_only(func):
    """Только владелец (TELEGRAM_CHAT_ID): чужие чаты молча игнорируются."""
    @async_exception_handler
    async def wrapper(update: Update, context: ContextTypes.DEFAULT_TYPE):
        chat = update.effective_chat.id if update.effective_chat else None
        if not TELEGRAM_CHAT_ID or str(chat) != TELEGRAM_CHAT_ID:
            logger.warning("Отклонена команда из чужого чата: %s", chat)
            return
        await func(update, context)
    return wrapper


@owner_only
async def start_command(update: Update, context: ContextTypes.DEFAULT_TYPE):
    """Обработчик команд /start и /help – выводит список доступных команд."""
    text = (
        "Привет!\nДоступные команды:\n"
        "/help – показать это сообщение с описанием команд\n"
        "/backup [service] – запустить бэкап (если не указан, для всех сервисов)\n"
        "/stop [service] – остановить сервис (если не указан, остановить все)\n"
        "/startservice [service] – запустить сервис (если не указан, запустить все)\n"
        "/status [service] – получить статус сервиса\n"
        "/health [service] – выполнить health check сервиса\n"
        "/update – обновить контейнеры\n"
        "/metrics – получить системные метрики\n"
    )
    await update.message.reply_text(text)


@owner_only
async def help_command(update: Update, context: ContextTypes.DEFAULT_TYPE):
    """Перенаправляет /help к start_command."""
    await start_command(update, context)


@owner_only
async def backup_command(update: Update, context: ContextTypes.DEFAULT_TYPE):
    """Обработчик команды /backup – запускает резервное копирование."""
    args = context.args
    if args:
        svc = args[0]
        safe_execute(make_backup, svc)
        await update.message.reply_text(f"Backup для сервиса {svc} запущен.")
    else:
        safe_execute(make_backup)
        await update.message.reply_text("Backup для всех сервисов запущен.")


@owner_only
async def stop_command(update: Update, context: ContextTypes.DEFAULT_TYPE):
    """Обработчик команды /stop – останавливает контейнеры."""
    args = context.args
    if args:
        svc = args[0]
        safe_execute(containers_stop, svc)
        await update.message.reply_text(f"Сервис {svc} остановлен.")
    else:
        safe_execute(containers_stop)
        await update.message.reply_text("Все сервисы остановлены.")


@owner_only
async def start_service_command(update: Update, context: ContextTypes.DEFAULT_TYPE):
    """Обработчик команды /startservice – запускает контейнеры."""
    args = context.args
    if args:
        svc = args[0]
        safe_execute(containers_start, svc)
        await update.message.reply_text(f"Сервис {svc} запущен.")
    else:
        safe_execute(containers_start)
        await update.message.reply_text("Все сервисы запущены.")


@owner_only
async def status_command(update: Update, context: ContextTypes.DEFAULT_TYPE):
    """Обработчик команды /status – возвращает статус сервисов."""
    args = context.args
    if args:
        svc = args[0]
        status = "Running" if is_service_running(svc) else "Stopped"
        await update.message.reply_text(f"Сервис {svc} – {status}.")
    else:
        statuses = status_all()
        if not statuses:
            await update.message.reply_text("Сервисы не найдены (проверьте MANAGER_PROJECTS).")
            return
        msg = "\n".join(f"{svc}: {status}" for svc, status in statuses.items())
        await update.message.reply_text(msg)


@owner_only
async def health_command(update: Update, context: ContextTypes.DEFAULT_TYPE):
    """Обработчик команды /health – выполняет health check сервисов."""
    args = context.args
    if args:
        results = health_check(args[0])
    else:
        results = health_check()
    if not results:
        await update.message.reply_text("Health check не настроен (нет HEALTH_<SVC>_URL).")
        return
    msg = "\n".join(f"{s}: {r}" for s, r in results.items())
    await update.message.reply_text(msg)


@owner_only
async def update_command(update: Update, context: ContextTypes.DEFAULT_TYPE):
    """Обработчик команды /update – обновляет контейнеры."""
    safe_execute(safe_container_update)
    await update.message.reply_text("Обновление контейнеров запущено.")


@owner_only
async def metrics_command(update: Update, context: ContextTypes.DEFAULT_TYPE):
    """Обработчик команды /metrics – возвращает системные метрики (CPU, память, диск, GPU)."""
    try:
        cpu = psutil.cpu_percent(interval=1)
        mem = psutil.virtual_memory()
        disk = psutil.disk_usage("/")
        load = gpu_load_percent()
        gpu_info = f"GPU: {load:.0f}% загрузка" if load is not None else "GPU: недоступна"
        msg = (
            f"CPU: {cpu}%\n"
            f"Память: {mem.percent}% использовано\n"
            f"Диск: {disk.percent}% использовано\n"
            f"{gpu_info}"
        )
        await update.message.reply_text(msg)
    except Exception as e:
        logger.error(f"Error in metrics_command: {e}", exc_info=True)
        await update.message.reply_text("Ошибка при получении метрик.")
        send_telegram(f"Error in metrics_command: {e}")


def schedule_tasks():
    """Регистрирует запланированные задачи (авто-бэкап/авто-обновление — по флагам)."""
    if SCHEDULED_BACKUP:
        schedule.every().day.at("03:00").do(lambda: safe_execute(make_backup))
    if SCHEDULED_UPDATES:
        schedule.every().day.at("04:00").do(lambda: safe_execute(safe_container_update))
    if shutil.which("nvidia-smi"):
        schedule.every(1).minutes.do(lambda: safe_execute(manage_resources))


async def schedule_loop():
    """Асинхронный цикл для выполнения запланированных задач."""
    while True:
        try:
            schedule.run_pending()
        except Exception as e:
            logger.error(f"Error in scheduled tasks: {e}", exc_info=True)
            send_telegram(f"Ошибка в запланированных задачах: {e}")
        await asyncio.sleep(CHECK_INTERVAL)


def scheduler_thread():
    """Планировщик в отдельном потоке (бот polling обязан жить в главном потоке)."""
    loop = asyncio.new_event_loop()
    asyncio.set_event_loop(loop)
    loop.run_until_complete(schedule_loop())


def build_application():
    """Application с обработчиками команд (и прокси, если TELEGRAM_PROXY задан)."""
    builder = ApplicationBuilder().token(TELEGRAM_TOKEN)
    if TELEGRAM_PROXY:
        # proxy() задаёт прокси только для Bot.request; get_updates_proxy() — для polling
        builder = builder.proxy(TELEGRAM_PROXY).get_updates_proxy(TELEGRAM_PROXY)
    application = builder.build()
    application.add_handler(CommandHandler("start", start_command))
    application.add_handler(CommandHandler("help", help_command))
    application.add_handler(CommandHandler("backup", backup_command))
    application.add_handler(CommandHandler("stop", stop_command))
    application.add_handler(CommandHandler("startservice", start_service_command))
    application.add_handler(CommandHandler("status", status_command))
    application.add_handler(CommandHandler("health", health_command))
    application.add_handler(CommandHandler("update", update_command))
    application.add_handler(CommandHandler("metrics", metrics_command))
    return application


def main():
    """Точка входа: бот (главный поток) + планировщик (фоновый поток)."""
    if not TELEGRAM_TOKEN:
        logger.error("TELEGRAM_TOKEN не задан — выход.")
        raise SystemExit(1)
    logger.info("DockerManager запущен (проекты: %s)", [" ".join(p) for p in manager_projects()])
    send_telegram("DockerManager запущен.")
    if STARTUP_UP:
        containers_up()
    else:
        logger.info("Автозапуск контейнеров при старте выключен (MANAGER_STARTUP_UP=0).")
    schedule_tasks()
    threading.Thread(target=scheduler_thread, daemon=True, name="scheduler").start()
    build_application().run_polling(drop_pending_updates=True)


if __name__ == "__main__":
    main()
