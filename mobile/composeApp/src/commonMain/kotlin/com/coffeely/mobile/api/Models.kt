package com.coffeely.mobile.api

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

@Serializable
data class UserDto(val id: String, val email: String, val role: String)

@Serializable
data class TokensDto(
    val access_token: String,
    val refresh_token: String,
    val token_type: String = "Bearer",
)

@Serializable
data class AuthResponse(val user: UserDto, val tokens: TokensDto)

// Регистрация может требовать подтверждения email: tokens придут после
// ввода кода из письма (/auth/verify-email).
@Serializable
data class RegisterResponse(
    val user: UserDto,
    val tokens: TokensDto? = null,
    val verification_required: Boolean = false,
    val email_sent: Boolean = false,
)

@Serializable
data class VerifyEmailRequest(val email: String, val code: String)

@Serializable
data class ResendVerificationRequest(val email: String)

@Serializable
data class ResendVerificationResponse(
    val email_sent: Boolean = false,
    val retry_after_seconds: Int = 0,
)

// Текущая загрузка точки: сколько ждать, если заказать сейчас.
@Serializable
data class PointLoadDto(
    val wait_seconds: Int = 0,
    val active_orders: Int = 0,
    val accept_eta_seconds: Int = 0,
    val is_open: Boolean = false,
    val on_break: Boolean = false,
    val opens_at: String = "",
    // Точное окончание живого перерыва бариста: гость видит, сколько минут
    // осталось, а не абстрактное «закрыто».
    val break_ends_at: String = "",
    val break_seconds_left: Long = 0,
)

@Serializable
data class PointDto(
    val id: String,
    val title: String,
    val brand_name: String = "",
    val address: String = "",
    // Координаты для карты. null — точка ещё не размечена владельцем:
    // в списке она есть, на карте её нет.
    val lat: Double? = null,
    val lng: Double? = null,
    val timezone: String = "",
    val load: PointLoadDto = PointLoadDto(),
)

@Serializable
data class PointsResponse(val points: List<PointDto> = emptyList())

// Добавка к напитку: сироп, овсяное молоко, доп. шот. Набор — у каждого
// товара свой, у части товаров добавок нет вовсе.
@Serializable
data class AddonDto(
    val id: String,
    val title: String,
    val price_minor: Long = 0,
    val prep_seconds: Int = 0,
)

@Serializable
data class MenuItemDto(
    val id: String,
    val title: String,
    val price_minor: Long,
    val prep_seconds: Int,
    val addons: List<AddonDto> = emptyList(),
)

@Serializable
data class MenuResponse(val menu: List<MenuItemDto> = emptyList())

@Serializable
data class OrderAddonDto(
    val addon_id: String = "",
    val title: String = "",
    val price_minor: Long = 0,
)

@Serializable
data class OrderItemDto(
    val menu_item_id: String,
    val title: String = "",
    val qty: Int,
    val price_minor: Long = 0,
    val addons: List<OrderAddonDto> = emptyList(),
)

@Serializable
data class OrderDto(
    val id: String,
    // Публичный номер вида LnLn («K7M2»): случайный, не раскрывает объём точки.
    val number: String,
    val point_id: String,
    val point_title: String = "",
    val client_id: String = "",
    val status: String,
    val pickup_slot_start: String,
    val pickup_slot_end: String,
    val deadline_at: String,
    val accept_by_at: String = "",
    val accept_in_seconds: Long = 0,
    // Причина отмены (обязательна для баристы) и окно выдачи готового заказа.
    val cancel_reason: String = "",
    val ready_at: String = "",
    val pickup_deadline_at: String = "",
    val pickup_seconds_left: Long = 0,
    val total_minor: Long = 0,
    val items: List<OrderItemDto> = emptyList(),
)

@Serializable
data class OrdersResponse(val orders: List<OrderDto> = emptyList())

// Запись KDS-очереди: поля заказа + срочность от движка дедлайна.
@Serializable
data class QueueEntryDto(
    val id: String,
    val number: String,
    val point_id: String,
    val status: String,
    val pickup_slot_start: String,
    val pickup_slot_end: String,
    val deadline_at: String,
    val accept_by_at: String = "",
    val accept_in_seconds: Long = 0,
    val cancel_reason: String = "",
    val ready_at: String = "",
    val pickup_deadline_at: String = "",
    val pickup_seconds_left: Long = 0,
    val total_minor: Long = 0,
    val items: List<OrderItemDto> = emptyList(),
    val until_deadline_seconds: Long = 0,
    val urgency: String = "",
)

// Состояние перерыва точки. Поле в JSON называется "break", а в Kotlin это
// ключевое слово — поэтому SerialName и имя breakState.
@Serializable
data class BreakStateDto(
    val active: Boolean = false,
    val ends_at: String = "",
    val seconds_left: Long = 0,
)

@Serializable
data class QueueResponse(
    val point_id: String,
    val cancel_enabled: Boolean = false,
    @SerialName("break") val breakState: BreakStateDto = BreakStateDto(),
    val orders: List<QueueEntryDto> = emptyList(),
)

// Точка, где бариста работает сегодня: график может вести его на разные
// точки в разные дни. Если графика на сегодня нет — основная точка аккаунта.
@Serializable
data class BaristaPointDto(
    val id: String,
    val title: String = "",
    val address: String = "",
    val shift_start: String = "",
    val shift_end: String = "",
    val on_break: Boolean = false,
    val break_ends_at: String = "",
    val break_seconds_left: Long = 0,
)

@Serializable
data class BaristaPointsResponse(val points: List<BaristaPointDto> = emptyList())

// Смена в графике бариста (месяц/день).
@Serializable
data class BaristaShiftDto(
    val id: String,
    val point_id: String,
    val point_title: String = "",
    val work_date: String = "",
    val starts_at: String = "",
    val ends_at: String = "",
)

@Serializable
data class BaristaShiftsResponse(val shifts: List<BaristaShiftDto> = emptyList())

@Serializable
data class BreakRequest(val minutes: Int)

@Serializable
data class CancelOrderRequest(val reason: String = "")

// Событие realtime-канала: {"type":"order_created"|"order_status","order":{...}}
@Serializable
data class WsEvent(val type: String, val order: OrderDto? = null)

@Serializable
data class ErrorResponse(val code: String = "", val message: String = "")

@Serializable
data class RegisterRequest(val email: String, val password: String)

@Serializable
data class LoginRequest(val email: String, val password: String)

@Serializable
data class CreateOrderRequest(
    val point_id: String,
    val items: List<OrderItemRef>,
)

@Serializable
data class OrderItemRef(
    val menu_item_id: String,
    val qty: Int,
    val addons: List<String> = emptyList(),
)

@Serializable
data class StatusRequest(val status: String, val reason: String = "")

// Токен устройства для push: provider — fcm (позже rustore/apns).
@Serializable
data class DeviceRequest(
    val token: String,
    val provider: String = "fcm",
    val platform: String = "android",
    val app_version: String = "",
    val device_model: String = "",
)

@Serializable
data class RefreshRequest(val refresh_token: String)

@Serializable
data class LogoutRequest(val refresh_token: String)

// Какие способы входа настроены на сервере (приложение прячет кнопки).
@Serializable
data class ProvidersResponse(val yandex: Boolean = false)

// --- юридические документы ---

@Serializable
data class LegalDocumentDto(
    val kind: String,
    val title: String = "",
    val version: String = "",
    val published_at: String = "",
    val applies_to: List<String> = emptyList(),
    val content_md: String = "",
)

@Serializable
data class LegalDocRef(val kind: String, val version: String)

@Serializable
data class AcceptLegalRequest(val documents: List<LegalDocRef> = emptyList())

@Serializable
data class LegalAcceptedDto(
    val kind: String = "",
    val version: String = "",
    val accepted_at: String = "",
)

@Serializable
data class LegalStatusDto(
    val role: String = "",
    val documents: List<LegalDocumentDto> = emptyList(),
    val pending: List<LegalDocumentDto> = emptyList(),
    val accepted: List<LegalAcceptedDto> = emptyList(),
)

// Ответ GET /app/version: что сервер думает про эту сборку приложения.
// update_required — версия ниже минимально допустимой: войти нельзя, только
// обновиться. update_available — есть новее, но обновиться можно и потом.
@Serializable
data class AppVersionDto(
    val platform: String = "android",
    val client_version_code: Int = 0,
    val update_available: Boolean = false,
    val update_required: Boolean = false,
    val latest_version_code: Int = 0,
    val latest_version_name: String = "",
    val min_supported_version_code: Int = 0,
    val download_url: String = "",
    val sha256: String = "",
    val size_bytes: Long = 0,
    val changelog: String = "",
)

// Токен из LoginSDK: сервер проверит его в Яндексе и выдаст свою сессию.
@Serializable
data class YandexTokenRequest(val token: String)

// Человекочитаемые подписи статусов и срочности.

// Что происходит с заказом — так, как это видит гость.
fun statusRu(status: String): String = when (status) {
    "created" -> "создан"
    "paid" -> "принят — бариста возьмёт в работу"
    "in_production" -> "готовится"
    "ready" -> "готов — забирайте"
    "given_out" -> "выдан"
    "cancelled" -> "отменён"
    "utilized" -> "утилизирован"
    else -> status
}

// Активные заказы — те, за которыми стоит следить.
fun isActive(status: String): Boolean = status in setOf("created", "paid", "in_production", "ready")

// Короткие подписи статусов для KDS-борды баристы: «на что ответил / на что нет»
// читается с первого взгляда.
fun statusKdsRu(status: String): String = when (status) {
    "paid" -> "новый · нет ответа"
    "in_production" -> "в работе"
    "ready" -> "готов"
    "given_out" -> "выдан"
    "cancelled" -> "отменён"
    "utilized" -> "утилизирован"
    else -> statusRu(status)
}

fun urgencyRu(urgency: String): String = when (urgency) {
    "overdue" -> "ПРОМАХ ДЕДЛАЙНА"
    "now" -> "делать сейчас"
    "soon" -> "скоро"
    "later" -> "время есть"
    else -> ""
}

// RFC3339 от бэкенда → "17:52" в часовом поясе телефона. Бэкенд отдаёт время
// в UTC (timestamptz), поэтому substring(11,16) показывал бы UTC — так нельзя.
// Если пояс определить не удалось, показываем московское время, но не UTC.
fun hhmm(iso: String): String = hhmmLocal(iso)

// Секунды ожидания → «~4 мин» (округление вверх, минимум 1 мин).
fun waitMinutes(seconds: Int): Int = if (seconds <= 0) 1 else (seconds + 59) / 60
