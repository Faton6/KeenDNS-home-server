import threading
import subprocess
import schedule
import time
import logging.handlers
import os
import GPUtil
import psutil
import requests
from dotenv import load_dotenv
import asyncio
from telegram import Update
from telegram.ext import ApplicationBuilder, CommandHandler, ContextTypes

# Определяем рабочую директорию скрипта
BASE_DIR = os.path.dirname(os.path.abspath(__file__))

# Загружаем переменные окружения из файла .env
load_dotenv(os.path.join(BASE_DIR, '.env'))
COMPOSE_FILE = os.getenv('COMPOSE_FILE')
if not COMPOSE_FILE:
    COMPOSE_FILE = os.path.join(BASE_DIR, "docker-compose.yml")
    print(f"COMPOSE_FILE не задан в .env. Используем значение по умолчанию: {COMPOSE_FILE}")

# Настройки Telegram
TELEGRAM_TOKEN = os.getenv("TELEGRAM_TOKEN")
TELEGRAM_CHAT_ID = os.getenv("TELEGRAM_CHAT_ID")

GPU_LOAD_THRESHOLD = int(os.getenv('GPU_LOAD_THRESHOLD', '50'))
CHECK_INTERVAL = int(os.getenv('CHECK_INTERVAL', '10'))

# Настройка логирования с ротацией
logger = logging.getLogger("DockerManager")
logger.setLevel(logging.INFO)
handler = logging.handlers.RotatingFileHandler(os.path.join(BASE_DIR, "manager.log"), maxBytes=5*1024*1024, backupCount=3)
formatter = logging.Formatter('%(asctime)s - %(levelname)s - %(message)s')
handler.setFormatter(formatter)
logger.addHandler(handler)


def send_telegram(msg: str):
    """
    Отправляет сообщение в Telegram.
    
    :param msg: Сообщение для отправки.
    """
    if TELEGRAM_TOKEN and TELEGRAM_CHAT_ID:
        try:
            requests.post(
                f"https://api.telegram.org/bot{TELEGRAM_TOKEN}/sendMessage",
                data={'chat_id': TELEGRAM_CHAT_ID, 'text': msg}
            )
        except Exception as e:
            logger.error(f"Telegram send error: {e}")


def safe_execute(func, *args, **kwargs):
    """
    Обёртка для выполнения функций с обработкой исключений.
    
    :param func: Функция для выполнения.
    """
    try:
        func(*args, **kwargs)
    except Exception as e:
        logger.error(f"Error in {func.__name__}: {e}", exc_info=True)
        send_telegram(f"Ошибка в {func.__name__}: {e}")


def run_compose(cmd: str):
    """
    Выполняет команду docker-compose.
    
    :param cmd: Команда docker-compose.
    """
    full_cmd = f'docker-compose -f "{COMPOSE_FILE}" {cmd}'
    try:
        subprocess.check_call(full_cmd, shell=True)
        logger.info(f"Compose команда '{cmd}' выполнена успешно.")
    except subprocess.CalledProcessError as e:
        logger.error(f"Ошибка выполнения '{cmd}': {e}")
        send_telegram(f"Ошибка docker-compose команды: {cmd}\n{e}")


def docker_available() -> bool:
    """
    Проверяет доступность Docker.
    
    :return: True, если Docker доступен, иначе False.
    """
    try:
        subprocess.check_output("docker ps", shell=True)
        return True
    except Exception as e:
        logger.error("Docker недоступен: " + str(e))
        send_telegram("Docker недоступен! Убедитесь, что Docker Desktop запущен.")
        return False


def containers_up():
    """Поднимает контейнеры через docker-compose."""
    if docker_available():
        run_compose("up -d")
    else:
        logger.warning("Контейнеры не поднимаются, т.к. Docker недоступен.")


def containers_stop(service=None):
    """
    Останавливает контейнеры.
    
    :param service: Имя сервиса для остановки. Если None, останавливаются все контейнеры.
    """
    if docker_available():
        if service:
            run_compose(f"stop {service}")
        else:
            run_compose("stop")
    else:
        logger.warning("Невозможно остановить контейнеры, Docker недоступен.")


def containers_start(service=None):
    """
    Запускает контейнеры.
    
    :param service: Имя сервиса для запуска. Если None, запускаются все контейнеры.
    """
    if docker_available():
        if service:
            run_compose(f"start {service}")
        else:
            run_compose("start")
    else:
        logger.warning("Невозможно запустить контейнеры, Docker недоступен.")


def containers_pause():
    """Приостанавливает контейнеры."""
    if docker_available():
        run_compose("pause")
    else:
        logger.warning("Невозможно приостановить контейнеры, Docker недоступен.")


def containers_unpause():
    """Возобновляет работу приостановленных контейнеров."""
    if docker_available():
        run_compose("unpause")
    else:
        logger.warning("Невозможно возобновить контейнеры, Docker недоступен.")


def safe_container_update():
    """
    Обновляет контейнеры: подтягивает изменения и перезапускает их.
    """
    logger.info("Проверка обновлений контейнеров...")
    if docker_available():
        run_compose("pull")
        run_compose("up -d --remove-orphans")
        logger.info("Контейнеры успешно обновлены.")
        send_telegram("Контейнеры успешно обновлены.")
    else:
        logger.warning("Обновление контейнеров невозможно, Docker недоступен.")


def make_backup(service=None):
    """
    Создает резервную копию данных.
    
    :param service: Имя сервиса для бэкапа. Если None, выполняется для всех настроенных сервисов.
    """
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
            if src and dst:
                os.makedirs(dst, exist_ok=True)
                logger.info(f"Копирование для {svc}: {src} -> {dst}")
                # Robocopy exit codes: 0-7 are success/partial success. >=8 is failure.
                result = subprocess.run(f'robocopy "{src}" "{dst}" /E /XO', shell=True)
                if result.returncode >= 8:
                    logger.error(f"Robocopy failed for {svc} with code {result.returncode}")
                    send_telegram(f"Бэкап {svc} завершился с ошибкой (код {result.returncode})")
                else:
                    logger.info(f"Бэкап {svc} успешно завершен (код {result.returncode})")
            else:
                logger.info(f"Для сервиса {svc} не найдена конфигурация бэкапа.")
        except Exception as e:
            logger.error(f"Ошибка при бэкапе {svc}: {e}")
            send_telegram(f"Ошибка при бэкапе {svc}: {e}")
    logger.info("Резервное копирование завершено.")


def health_check(service=None) -> dict:
    """
    Выполняет health check для сервисов по заданным URL.
    
    :param service: Имя сервиса для проверки. Если None, проверяются все настроенные сервисы.
    :return: Словарь с результатами проверки.
    """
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


def is_service_running(service: str) -> bool:
    """
    Проверяет, запущен ли указанный сервис.
    
    :param service: Имя сервиса.
    :return: True, если сервис работает, иначе False.
    """
    try:
        output = subprocess.check_output(
            f'docker-compose -f "{COMPOSE_FILE}" ps {service}', 
            shell=True, 
            universal_newlines=True
        )
        return "Up" in output
    except Exception as e:
        logger.error(f"Ошибка проверки статуса {service}: {e}")
        return False


def status_all() -> dict:
    """
    Получает статус всех сервисов из docker-compose.
    
    :return: Словарь, где ключ – имя сервиса, значение – его статус.
    """
    try:
        output = subprocess.check_output(
            f'docker-compose -f "{COMPOSE_FILE}" config --services', 
            shell=True, 
            universal_newlines=True
        )
        services = output.strip().splitlines()
    except Exception as e:
        logger.error("Ошибка получения списка сервисов: " + str(e))
        services = []
    statuses = {}
    for svc in services:
        statuses[svc] = "Running" if is_service_running(svc) else "Stopped"
    return statuses


def gpu_under_load() -> bool:
    """
    Проверяет, находится ли GPU под высокой нагрузкой.
    
    :return: True, если нагрузка превышает порог, иначе False.
    """
    try:
        gpus = GPUtil.getGPUs()
        return any(gpu.load * 100 >= GPU_LOAD_THRESHOLD for gpu in gpus)
    except Exception as e:
        logger.error("Ошибка проверки загрузки GPU: " + str(e))
        return False


def manage_resources():
    """
    Управляет ресурсами: при высокой загрузке GPU приостанавливает контейнеры и возобновляет их работу после снижения нагрузки.
    """
    if gpu_under_load():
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
    """
    Декоратор для обработки исключений в асинхронных Telegram‑обработчиках.
    """
    async def wrapper(update: Update, context: ContextTypes.DEFAULT_TYPE):
        try:
            await func(update, context)
        except Exception as e:
            logger.error(f"Exception in {func.__name__}: {e}", exc_info=True)
            await update.message.reply_text("Произошла ошибка при выполнении команды.")
            send_telegram(f"Exception in {func.__name__}: {e}")
    return wrapper


@async_exception_handler
async def start_command(update: Update, context: ContextTypes.DEFAULT_TYPE):
    """
    Обработчик команд /start и /help – выводит список доступных команд.
    """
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


@async_exception_handler
async def help_command(update: Update, context: ContextTypes.DEFAULT_TYPE):
    """Перенаправляет /help к start_command."""
    await start_command(update, context)


@async_exception_handler
async def backup_command(update: Update, context: ContextTypes.DEFAULT_TYPE):
    """
    Обработчик команды /backup – запускает резервное копирование.
    
    :param service: опциональный аргумент – имя сервиса.
    """
    args = context.args
    if args:
        svc = args[0]
        safe_execute(make_backup, svc)
        await update.message.reply_text(f"Backup для сервиса {svc} запущен.")
    else:
        safe_execute(make_backup)
        await update.message.reply_text("Backup для всех сервисов запущен.")


@async_exception_handler
async def stop_command(update: Update, context: ContextTypes.DEFAULT_TYPE):
    """
    Обработчик команды /stop – останавливает контейнеры.
    
    :param service: опциональный аргумент – имя сервиса.
    """
    args = context.args
    if args:
        svc = args[0]
        safe_execute(containers_stop, svc)
        await update.message.reply_text(f"Сервис {svc} остановлен.")
    else:
        safe_execute(containers_stop)
        await update.message.reply_text("Все сервисы остановлены.")


@async_exception_handler
async def start_service_command(update: Update, context: ContextTypes.DEFAULT_TYPE):
    """
    Обработчик команды /startservice – запускает контейнеры.
    
    :param service: опциональный аргумент – имя сервиса.
    """
    args = context.args
    if args:
        svc = args[0]
        safe_execute(containers_start, svc)
        await update.message.reply_text(f"Сервис {svc} запущен.")
    else:
        safe_execute(containers_start)
        await update.message.reply_text("Все сервисы запущены.")


@async_exception_handler
async def status_command(update: Update, context: ContextTypes.DEFAULT_TYPE):
    """
    Обработчик команды /status – возвращает статус сервисов.
    
    :param service: опциональный аргумент – имя сервиса.
    """
    args = context.args
    if args:
        svc = args[0]
        status = "Running" if is_service_running(svc) else "Stopped"
        await update.message.reply_text(f"Сервис {svc} – {status}.")
    else:
        statuses = status_all()
        msg = "\n".join(f"{svc}: {status}" for svc, status in statuses.items())
        await update.message.reply_text(msg)


@async_exception_handler
async def health_command(update: Update, context: ContextTypes.DEFAULT_TYPE):
    """
    Обработчик команды /health – выполняет health check сервисов.
    
    :param service: опциональный аргумент – имя сервиса.
    """
    args = context.args
    if args:
        svc = args[0]
        results = health_check(svc)
        msg = "\n".join(f"{s}: {r}" for s, r in results.items())
        await update.message.reply_text(msg)
    else:
        results = health_check()
        msg = "\n".join(f"{s}: {r}" for s, r in results.items())
        await update.message.reply_text(msg)


@async_exception_handler
async def update_command(update: Update, context: ContextTypes.DEFAULT_TYPE):
    """
    Обработчик команды /update – обновляет контейнеры.
    """
    safe_execute(safe_container_update)
    await update.message.reply_text("Обновление контейнеров запущено.")


@async_exception_handler
async def metrics_command(update: Update, context: ContextTypes.DEFAULT_TYPE):
    """
    Обработчик команды /metrics – возвращает системные метрики (CPU, память, диск, GPU).
    """
    try:
        cpu = psutil.cpu_percent(interval=1)
        mem = psutil.virtual_memory()
        disk = psutil.disk_usage('/')
        gpus = GPUtil.getGPUs()
        gpu_info = "\n".join([f"GPU {gpu.id}: {gpu.load*100:.1f}% загрузка" for gpu in gpus]) if gpus else "Информация о GPU недоступна."
        msg = (f"CPU: {cpu}%\n"
               f"Память: {mem.percent}% использовано\n"
               f"Диск: {disk.percent}% использовано\n"
               f"{gpu_info}")
        await update.message.reply_text(msg)
    except Exception as e:
        logger.error(f"Error in metrics_command: {e}", exc_info=True)
        await update.message.reply_text("Ошибка при получении метрик.")
        send_telegram(f"Error in metrics_command: {e}")


def schedule_tasks():
    """
    Регистрирует запланированные задачи:
      - Резервное копирование в 03:00
      - Обновление контейнеров в 04:00
      - Управление ресурсами каждые 1 минуту
    """
    schedule.every().day.at("03:00").do(lambda: safe_execute(make_backup))
    schedule.every().day.at("04:00").do(lambda: safe_execute(safe_container_update))
    schedule.every(1).minutes.do(lambda: safe_execute(manage_resources))


async def schedule_loop():
    """
    Асинхронный цикл для выполнения запланированных задач.
    """
    while True:
        try:
            schedule.run_pending()
        except Exception as e:
            logger.error(f"Error in scheduled tasks: {e}", exc_info=True)
            send_telegram(f"Ошибка в запланированных задачах: {e}")
        await asyncio.sleep(CHECK_INTERVAL)


def bot_thread():
    """
    Функция для запуска Telegram‑бота в отдельном потоке.
    """
    # Создаем новый event loop для этого потока
    asyncio.set_event_loop(asyncio.new_event_loop())
    application = ApplicationBuilder().token(TELEGRAM_TOKEN).build()
    application.add_handler(CommandHandler("start", start_command))
    application.add_handler(CommandHandler("help", help_command))
    application.add_handler(CommandHandler("backup", backup_command))
    application.add_handler(CommandHandler("stop", stop_command))
    application.add_handler(CommandHandler("startservice", start_service_command))
    application.add_handler(CommandHandler("status", status_command))
    application.add_handler(CommandHandler("health", health_command))
    application.add_handler(CommandHandler("update", update_command))
    application.add_handler(CommandHandler("metrics", metrics_command))
    application.run_polling()


async def main_async():
    """
    Основная асинхронная функция запуска сервиса.
    
    Запускает:
      - Инициализацию и запуск Docker контейнеров
      - Запуск запланированных задач
      - Запуск Telegram‑бота
    """
    logger.info("DockerManager запущен")
    send_telegram("DockerManager запущен.")
    containers_up()
    schedule_tasks()
    
    # Запускаем бота в отдельном потоке через asyncio.to_thread и параллельно цикл планировщика
    bot_task = asyncio.create_task(asyncio.to_thread(bot_thread))
    scheduler_task = asyncio.create_task(schedule_loop())
    await asyncio.gather(bot_task, scheduler_task)


if __name__ == "__main__":
    # Запускаем основной асинхронный цикл
    asyncio.run(main_async())
