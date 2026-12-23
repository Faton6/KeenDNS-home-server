"""
Telegram-бот Hermes: allowlist chat_id/user_id, топик=задача, чекпоинты,
голос через STT, /recon для CTF. TODO: фото не идут в vision LM Studio.
СОХРАНИ КАК agent/app/telegram_bot.py"""
import logging

from telegram import Update
from telegram.ext import Application, MessageHandler, CommandHandler, ContextTypes, filters

from app.config import config
from app.db import get_topic, create_topic, update_topic_stage, write_audit
from app.orchestrator import (
    classify_task, new_task_slug, project_path_for, write_intake,
    run_business_analyst, run_software_architect,
    set_state, append_clarification, read_clarifications,
)
from app.tool_runner_client import recon as tool_runner_recon
from app.stt_client import transcribe as stt_transcribe

logger = logging.getLogger("hermes.telegram_bot")

AFFIRMATIVE = {"да", "ok", "окей", "go", "поехали", "yes", "подтверждаю", "го"}
NEGATIVE = {"нет", "no", "стоп", "отмена", "cancel"}


def _is_allowed(update: Update) -> bool:
    user = update.effective_user
    chat = update.effective_chat
    if chat is None or user is None:
        return False
    return chat.id == config.TELEGRAM_ALLOWED_CHAT_ID and user.id == config.TELEGRAM_ALLOWED_USER_ID


async def _reject_and_reveal_ids(update: Update):
    user = update.effective_user
    chat = update.effective_chat
    logger.warning(
        "Rejected message from chat_id=%s user_id=%s (not in allowlist).",
        chat.id if chat else None, user.id if user else None,
    )


async def handle_text(update: Update, context: ContextTypes.DEFAULT_TYPE):
    if not _is_allowed(update):
        await _reject_and_reveal_ids(update)
        return
    text = update.message.text.strip()
    if text.startswith("/recon"):
        await handle_recon_command(update, context)
        return
    await _process_message(update, context, text)


async def handle_voice(update: Update, context: ContextTypes.DEFAULT_TYPE):
    if not _is_allowed(update):
        await _reject_and_reveal_ids(update)
        return
    voice = update.message.voice or update.message.audio
    file = await context.bot.get_file(voice.file_id)
    audio_bytes = await file.download_as_bytearray()
    try:
        text = await stt_transcribe(bytes(audio_bytes))
    except Exception as e:
        await update.message.reply_text(f"Не удалось распознать голосовое сообщение: {e}")
        return
    await update.message.reply_text(f"Распознано: {text}")
    await _process_message(update, context, text)


async def _process_message(update: Update, context: ContextTypes.DEFAULT_TYPE, text: str):
    chat_id = update.effective_chat.id
    thread_id = update.message.message_thread_id
    topic = get_topic(chat_id, thread_id)

    if topic is None:
        await _start_new_task(update, chat_id, thread_id, text)
        return

    project_path = topic["project_path"]
    task_slug = topic["task_slug"]
    stage = topic["stage"]

    if stage == "awaiting_clarification":
        append_clarification(project_path, text)
        write_audit("orchestrator-router", task_slug, "clarification:received", text, "L1", task_slug, "appended", True)
        await _advance_after_clarification(update, topic)
        return

    if stage == "awaiting_analysis_approval":
        await _handle_analysis_checkpoint(update, topic, text)
        return

    if stage == "awaiting_architecture_approval":
        await _handle_architecture_checkpoint(update, topic, text)
        return

    if stage in ("pentest_ready", "done"):
        await update.message.reply_text(
            "Задача этого топика уже классифицирована/завершена. Для CTF-разведки "
            "используй /recon <target> (таргет должен быть в ctf-workspace/targets_allowlist.txt). "
            "Для новой задачи открой новый топик."
        )
        return

    await update.message.reply_text(f"Неизвестная стадия задачи: {stage!r}. Проверь telegram_topics в Postgres.")


async def _start_new_task(update: Update, chat_id: int, thread_id, text: str):
    classification = await classify_task(text)
    task_slug = new_task_slug(text)
    project_path = project_path_for(task_slug)
    write_intake(project_path, task_slug, text, classification)

    autonomy = classification.get("autonomy_level", "L1")
    task_type = classification.get("task_type", "other")
    create_topic(chat_id, thread_id, task_slug, project_path, autonomy, task_type)
    write_audit("orchestrator-router", task_slug, "task:classified",
                classification.get("classification_summary", ""), autonomy, task_type, "topic created", True)

    prior = classification.get("prior_matches") or []
    prior_note = ""
    if prior:
        prior_note = "\n\nНайдена похожая прошлая задача — можем переиспользовать наработки: " + prior[0]["task_slug"]

    if classification.get("needs_clarification"):
        set_state(project_path, stage="awaiting_clarification")
        update_topic_stage(chat_id, thread_id, "awaiting_clarification")
        await update.message.reply_text(
            f"Классификация: {task_type}.{prior_note}\n\nУточняющий вопрос: {classification.get('clarifying_question')}"
        )
        return

    if task_type == "pentest":
        update_topic_stage(chat_id, thread_id, "pentest_ready")
        await update.message.reply_text(
            f"Классификация: pentest.{prior_note}\n\nРабочая папка создана: {task_slug}. "
            "Используй /recon <target> для разведки (target должен быть в ctf-workspace/targets_allowlist.txt)."
        )
        return

    if task_type == "development":
        await update.message.reply_text(f"Классификация: development.{prior_note}\n\nЗапускаю бизнес-анализ...")
        analysis = await run_business_analyst(project_path, task_slug, text, "")
        update_topic_stage(chat_id, thread_id, "awaiting_analysis_approval")
        set_state(project_path, stage="awaiting_analysis_approval")
        await update.message.reply_text(
            f"Готов бизнес-анализ (02-analysis.md):\n\n{analysis[:3000]}\n\n"
            'Чекпоинт: продолжить к архитектуре? Ответь "да" / "нет" / опиши правки.'
        )
        return

    update_topic_stage(chat_id, thread_id, "done")
    await update.message.reply_text(
        f"Классификация: {task_type}.{prior_note}\n\n{classification.get('classification_summary')}\n\n"
        "Для этого типа задач в MVP автоматическая цепочка персон не подключена "
        "(реализована только development: business-analyst -> software-architect)."
    )


async def _advance_after_clarification(update: Update, topic: dict):
    chat_id = topic["chat_id"]
    thread_id = topic["message_thread_id"]
    project_path = topic["project_path"]
    task_slug = topic["task_slug"]
    task_type = topic["task_type"]

    if task_type != "development":
        update_topic_stage(chat_id, thread_id, "done")
        await update.message.reply_text("Уточнение получено. Для этого типа задачи авто-цепочка не подключена в MVP.")
        return

    clarifications = read_clarifications(project_path)
    with open(f"{project_path}/00-intake.md", "r", encoding="utf-8") as f:
        intake_text = f.read()

    await update.message.reply_text("Уточнение получено. Запускаю бизнес-анализ...")
    analysis = await run_business_analyst(project_path, task_slug, intake_text, clarifications)
    update_topic_stage(chat_id, thread_id, "awaiting_analysis_approval")
    await update.message.reply_text(
        f"Готов бизнес-анализ (02-analysis.md):\n\n{analysis[:3000]}\n\n"
        'Чекпоинт: продолжить к архитектуре? Ответь "да" / "нет" / опиши правки.'
    )


async def _handle_analysis_checkpoint(update: Update, topic: dict, text: str):
    chat_id = topic["chat_id"]
    thread_id = topic["message_thread_id"]
    project_path = topic["project_path"]
    task_slug = topic["task_slug"]
    normalized = text.strip().lower()

    if normalized in NEGATIVE:
        update_topic_stage(chat_id, thread_id, "done")
        write_audit("orchestrator-router", task_slug, "checkpoint:analysis_rejected", text, "L1", task_slug, "cancelled", True)
        await update.message.reply_text("Хорошо, останавливаюсь на этапе анализа. Топик помечен как завершённый.")
        return

    if normalized in AFFIRMATIVE:
        await update.message.reply_text("Запускаю проектирование архитектуры...")
        architecture = await run_software_architect(project_path, task_slug)
        update_topic_stage(chat_id, thread_id, "awaiting_architecture_approval")
        await update.message.reply_text(
            f"Готова архитектура (04-architecture.md):\n\n{architecture[:3000]}\n\n"
            'Чекпоинт: архитектура принята? Ответь "да" / "нет" / опиши правки.'
        )
        return

    await update.message.reply_text("Правки к анализу приняты. Перезапускаю бизнес-анализ с учётом правок...")
    analysis = await run_business_analyst(project_path, task_slug, text, f"Правки пользователя: {text}")
    await update.message.reply_text(
        f"Обновлённый анализ:\n\n{analysis[:3000]}\n\nЧекпоинт: продолжить к архитектуре? \"да\"/\"нет\"/правки."
    )


async def _handle_architecture_checkpoint(update: Update, topic: dict, text: str):
    chat_id = topic["chat_id"]
    thread_id = topic["message_thread_id"]
    project_path = topic["project_path"]
    task_slug = topic["task_slug"]
    normalized = text.strip().lower()

    if normalized in NEGATIVE:
        update_topic_stage(chat_id, thread_id, "done")
        write_audit("orchestrator-router", task_slug, "checkpoint:architecture_rejected", text, "L1", task_slug, "cancelled", True)
        await update.message.reply_text("Хорошо, останавливаюсь на этапе архитектуры. Топик помечен как завершённый.")
        return

    if normalized in AFFIRMATIVE:
        update_topic_stage(chat_id, thread_id, "done")
        write_audit("orchestrator-router", task_slug, "checkpoint:architecture_approved", text, "L1", task_slug, "done", True)
        await update.message.reply_text(
            "Архитектура принята. Цепочка business-analyst -> software-architect завершена, "
            "артефакты сохранены в рабочей папке задачи и записаны в RAG. "
            "Разработка (software-developer) — следующий этап, не входит в MVP-автоматизацию."
        )
        return

    await update.message.reply_text("Правки к архитектуре приняты. Перезапускаю проектирование архитектуры...")
    architecture = await run_software_architect(project_path, task_slug)
    await update.message.reply_text(
        f"Обновлённая архитектура:\n\n{architecture[:3000]}\n\nЧекпоинт: архитектура принята? \"да\"/\"нет\"/правки."
    )


async def handle_recon_command(update: Update, context: ContextTypes.DEFAULT_TYPE):
    chat_id = update.effective_chat.id
    thread_id = update.message.message_thread_id
    topic = get_topic(chat_id, thread_id)
    task_slug = topic["task_slug"] if topic else new_task_slug("adhoc-recon")

    parts = update.message.text.strip().split()
    if len(parts) < 2:
        await update.message.reply_text("Использование: /recon <target> (target должен быть в ctf-workspace/targets_allowlist.txt)")
        return

    target = parts[1]
    await update.message.reply_text(f"Запускаю recon-enumeration (nmap) против {target} через tool-runner...")
    result = await tool_runner_recon(task_slug, target, reasoning=f"Telegram /recon by owner in task {task_slug}")

    if "error" in result:
        await update.message.reply_text(f"Ошибка tool-runner ({result['error']}): {result.get('detail')}")
        return

    stdout_preview = result.get("stdout", "")[:3000]
    await update.message.reply_text(
        f"Recon завершён: {result.get('outcome')} за {result.get('duration_seconds')}с\n\n{stdout_preview}"
    )


def build_application() -> Application:
    application = Application.builder().token(config.TELEGRAM_BOT_TOKEN).build()
    application.add_handler(CommandHandler("recon", handle_recon_command))
    application.add_handler(MessageHandler(filters.VOICE | filters.AUDIO, handle_voice))
    application.add_handler(MessageHandler(filters.TEXT & ~filters.COMMAND, handle_text))
    return application
