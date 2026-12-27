package com.coffeely.mobile.api

import io.ktor.client.HttpClient
import io.ktor.client.call.body
import io.ktor.client.plugins.UserAgent
import io.ktor.client.plugins.contentnegotiation.ContentNegotiation
import io.ktor.client.plugins.websocket.WebSockets
import io.ktor.client.plugins.websocket.webSocket
import io.ktor.client.request.delete
import io.ktor.client.request.get
import io.ktor.client.request.header
import io.ktor.client.request.post
import io.ktor.client.request.setBody
import io.ktor.client.statement.HttpResponse
import io.ktor.client.statement.bodyAsText
import io.ktor.http.ContentType
import io.ktor.http.contentType
import io.ktor.http.isSuccess
import io.ktor.serialization.kotlinx.json.json
import io.ktor.websocket.Frame
import io.ktor.websocket.readText
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.flow
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.serialization.json.Json

// Адрес API приходит из сборки (BuildConfig.API_BASE_URL): в CI — прод,
// локально — эмулятор (10.0.2.2 виден как хост-машина).
internal expect fun platformApiBaseUrl(): String

class ApiClient(baseUrl: String = platformApiBaseUrl()) {
    private val base = baseUrl.trimEnd('/')

    // http://host:8080 → ws://host:8080; https:// → wss://
    private val wsBase = when {
        base.startsWith("https://") -> "wss://" + base.removePrefix("https://")
        base.startsWith("http://") -> "ws://" + base.removePrefix("http://")
        else -> base
    }

    private val json = Json { ignoreUnknownKeys = true }

    private val client = HttpClient {
        install(ContentNegotiation) {
            json(this@ApiClient.json)
        }
        install(WebSockets)
        // Вместо дефолтного «ktor-client» — приложение, сборка, ОС и устройство:
        // этот User-Agent сохраняется в акцептах документов как доказательство.
        install(UserAgent) {
            agent = platformUserAgent
        }
    }

    // Обновление access-токена сериализуем: параллельные 401 не должны
    // ротировать refresh несколько раз (старый токен сгорит как «reuse»).
    private val refreshMutex = Mutex()

    // --- аутентификация ---

    suspend fun register(email: String, password: String): Result<RegisterResponse> = runCatching {
        postJson("/auth/register", RegisterRequest(email, password), auth = false)
    }

    // Код из письма → подтверждение email и токены (вход сразу после регистрации).
    suspend fun verifyEmail(email: String, code: String): Result<AuthResponse> = runCatching {
        postJson("/auth/verify-email", VerifyEmailRequest(email, code), auth = false)
    }

    suspend fun resendVerification(email: String): Result<ResendVerificationResponse> = runCatching {
        postJson("/auth/resend-verification", ResendVerificationRequest(email), auth = false)
    }

    suspend fun login(email: String, password: String): Result<AuthResponse> = runCatching {
        postJson("/auth/login", LoginRequest(email, password), auth = false)
    }

    suspend fun refresh(refreshToken: String): Result<AuthResponse> = runCatching {
        postJson("/auth/refresh", RefreshRequest(refreshToken), auth = false)
    }

    suspend fun me(): Result<UserDto> = runCatching { getJson("/auth/me") }

    // Яндекс ID как дополнительный способ входа: токен приходит из LoginSDK.
    suspend fun authProviders(): Result<ProvidersResponse> = runCatching {
        getJson("/auth/providers", auth = false)
    }

    // Проверка обновлений приложения. Эндпоинт публичный: спрашиваем до входа,
    // иначе гость со сломанной версией упрётся в логин и не узнает об обновлении.
    suspend fun appVersion(versionCode: Int): Result<AppVersionDto> = runCatching {
        getJson("/app/version?platform=$platformName&version_code=$versionCode", auth = false)
    }
    suspend fun loginWithYandex(token: String): Result<AuthResponse> = runCatching {
        postJson("/auth/yandex/token", YandexTokenRequest(token), auth = false)
    }

    suspend fun logout(refreshToken: String): Result<Unit> = runCatching {
        val resp = client.post("$base/auth/logout") {
            contentType(ContentType.Application.Json)
            setBody(LogoutRequest(refreshToken))
            TokenStore.access?.let { header("Authorization", "Bearer $it") }
        }
        if (!resp.status.isSuccess()) throw ApiException("не удалось выйти (${resp.status.value})")
    }

    // --- юридические документы ---

    suspend fun legalStatus(): Result<LegalStatusDto> = runCatching { getJson("/legal/acceptance") }

    suspend fun legalDocument(kind: String): Result<LegalDocumentDto> = runCatching {
        getJson("/legal/documents/$kind", auth = false)
    }

    // Пустой список = принять все текущие документы роли (после регистрации).
    suspend fun acceptLegal(documents: List<LegalDocRef> = emptyList()): Result<LegalStatusDto> =
        runCatching { postJson("/legal/acceptance", AcceptLegalRequest(documents)) }

    // --- клиентский флоу ---

    suspend fun points(): Result<PointsResponse> = runCatching { getJson("/points") }

    suspend fun menu(pointId: String): Result<MenuResponse> =
        runCatching { getJson("/points/$pointId/menu") }

    // Окно производства не передаётся: его назначает точка по текущей очереди.
    suspend fun createOrder(pointId: String, items: List<OrderItemRef>): Result<OrderDto> =
        runCatching { postJson("/orders", CreateOrderRequest(pointId, items)) }

    suspend fun order(id: String): Result<OrderDto> = runCatching { getJson("/orders/$id") }

    suspend fun myOrders(): Result<OrdersResponse> = runCatching { getJson("/orders") }

    // Гость отменяет заказ, пока бариста не перевёл его в производство.
    // Причина необязательна, но сохраняется в истории отмен для админки.
    suspend fun cancelOrder(id: String, reason: String = ""): Result<OrderDto> = runCatching {
        val resp = send {
            client.post("$base/orders/$id/cancel") {
                jsonBody(CancelOrderRequest(reason))
                addAuth()
            }
        }
        resp.bodyOrThrow<OrderDto>()
    }

    // --- бариста (KDS) ---

    // Точки, где бариста работает сегодня (по графику), и сам график.
    suspend fun baristaPoints(): Result<BaristaPointsResponse> =
        runCatching { getJson("/barista/points") }

    // Пустой диапазон — текущий месяц (сервер подставляет сам).
    suspend fun baristaShifts(from: String = "", to: String = ""): Result<BaristaShiftsResponse> =
        runCatching {
            val suffix = if (from.isBlank() || to.isBlank()) "" else "?from=$from&to=$to"
            getJson("/barista/shifts$suffix")
        }

    // point_id необязателен: без него сервер берёт первую доступную точку.
    suspend fun queue(pointId: String? = null): Result<QueueResponse> = runCatching {
        val suffix = if (pointId.isNullOrBlank()) "" else "?point_id=$pointId"
        getJson("/barista/queue$suffix")
    }

    // Realtime-канал точки (WebSocket): новые заказы и смены статусов без поллинга.
    // Поток завершается при обрыве; вызывающий переподключается.
    fun pointEvents(pointId: String): Flow<WsEvent> = flow {
        client.webSocket(
            urlString = wsBase + "/ws/points/" + pointId,
            request = {
                TokenStore.access?.let { header("Authorization", "Bearer $it") }
            },
        ) {
            for (frame in incoming) {
                if (frame is Frame.Text) {
                    val event = runCatching {
                        json.decodeFromString<WsEvent>(frame.readText())
                    }.getOrNull()
                    if (event != null) emit(event)
                }
            }
        }
    }

    // Realtime-канал клиента: статусы его заказов.
    fun myEvents(): Flow<WsEvent> = flow {
        client.webSocket(
            urlString = wsBase + "/ws/orders",
            request = {
                TokenStore.access?.let { header("Authorization", "Bearer $it") }
            },
        ) {
            for (frame in incoming) {
                if (frame is Frame.Text) {
                    val event = runCatching {
                        json.decodeFromString<WsEvent>(frame.readText())
                    }.getOrNull()
                    if (event != null) emit(event)
                }
            }
        }
    }

    suspend fun setStatus(orderId: String, status: String, reason: String = ""): Result<OrderDto> = runCatching {
        postJson("/barista/orders/$orderId/status", StatusRequest(status, reason))
    }

    // Перерыв бариста: точка закрывается для гостей на N минут.
    suspend fun startBreak(pointId: String, minutes: Int): Result<BreakStateDto> = runCatching {
        postJson("/barista/points/$pointId/break", BreakRequest(minutes))
    }

    suspend fun endBreak(pointId: String): Result<BreakStateDto> = runCatching {
        val resp = send { client.delete("$base/barista/points/$pointId/break") { addAuth() } }
        resp.bodyOrThrow()
    }

    // --- push-уведомления ---

    // Токен устройства привязывается к текущему аккаунту: по нему сервер шлёт
    // «заказ готов» и прочие события, когда приложение закрыто.
    suspend fun registerDevice(
        token: String,
        provider: String = "fcm",
        platform: String = platformName,
        appVersion: String = "",
        deviceModel: String = "",
    ): Result<Unit> = runCatching {
        val resp = send {
            client.post("$base/devices") {
                jsonBody(DeviceRequest(token, provider, platform, appVersion, deviceModel))
                addAuth()
            }
        }
        if (!resp.status.isSuccess()) {
            throw ApiException("не удалось привязать устройство (${resp.status.value})")
        }
    }

    // Выход из аккаунта: этому устройству уведомления больше не нужны.
    suspend fun unregisterDevice(token: String): Result<Unit> = runCatching {
        val resp = send { client.delete("$base/devices/$token") { addAuth() } }
        if (!resp.status.isSuccess()) {
            throw ApiException("не удалось отвязать устройство (${resp.status.value})")
        }
    }

    // --- транспорт ---

    private suspend inline fun <reified T> getJson(path: String, auth: Boolean = true): T {
        val resp = if (auth) send { client.get("$base$path") { addAuth() } } else {
            client.get("$base$path")
        }
        return resp.bodyOrThrow()
    }

    private suspend inline fun <reified T> postJson(path: String, body: Any, auth: Boolean = true): T {
        val resp = if (auth) send {
            client.post("$base$path") {
                jsonBody(body)
                addAuth()
            }
        } else {
            client.post("$base$path") { jsonBody(body) }
        }
        return resp.bodyOrThrow()
    }

    private fun io.ktor.client.request.HttpRequestBuilder.jsonBody(body: Any) {
        contentType(ContentType.Application.Json)
        setBody(body)
    }

    private fun io.ktor.client.request.HttpRequestBuilder.addAuth() {
        TokenStore.access?.let { header("Authorization", "Bearer $it") }
    }

    // send выполняет запрос и при 401 один раз обновляет сессию. Если refresh
    // просрочен (гость не заходил месяц), TokenStore очищается, а SessionBus
    // сообщает приложению: «вы давно не заходили — войдите снова».
    private suspend fun send(request: suspend () -> HttpResponse): HttpResponse {
        val usedAccess = TokenStore.access
        val first = request()
        if (first.status.value != 401 || usedAccess == null) return first

        // Тело ответа нужно прочитать, иначе соединение остаётся занятым.
        val errorText = runCatching { first.bodyAsText() }.getOrNull().orEmpty()
        if (refreshAccess(usedAccess)) {
            return request()
        }
        val code = runCatching { json.decodeFromString<ErrorResponse>(errorText).code }
            .getOrNull().orEmpty()
        throw ApiException(
            message = when (code) {
                "session_expired" -> "Вы давно не заходили — войдите снова."
                else -> "Сессия истекла — войдите снова."
            },
            code = code.ifBlank { "unauthorized" },
        )
    }

    private suspend fun refreshAccess(usedAccess: String?): Boolean {
        val refresh = TokenStore.refresh ?: run {
            expireSession(idle = false)
            return false
        }
        return refreshMutex.withLock {
            // Пока ждали мьютекс, другая корутина уже обновила access.
            if (TokenStore.access != null && TokenStore.access != usedAccess) {
                return@withLock true
            }
            val resp = runCatching {
                client.post("$base/auth/refresh") {
                    contentType(ContentType.Application.Json)
                    setBody(RefreshRequest(refresh))
                }
            }.getOrElse {
                expireSession(idle = false)
                return@withLock false
            }
            if (!resp.status.isSuccess()) {
                val code = runCatching { resp.body<ErrorResponse>().code }.getOrNull().orEmpty()
                expireSession(idle = code == "session_expired")
                return@withLock false
            }
            val data = runCatching { resp.body<AuthResponse>() }.getOrElse {
                expireSession(idle = false)
                return@withLock false
            }
            TokenStore.set(data.tokens.access_token, data.tokens.refresh_token)
            true
        }
    }

    private fun expireSession(idle: Boolean) {
        TokenStore.clear()
        SessionBus.notifyExpired(idle)
    }

    private suspend inline fun <reified T> HttpResponse.bodyOrThrow(): T {
        if (!status.isSuccess()) {
            val parsed = runCatching { body<ErrorResponse>() }.getOrNull()
            throw ApiException(
                message = parsed?.message?.takeIf { it.isNotBlank() } ?: "ошибка ${status.value}",
                code = parsed?.code.orEmpty(),
            )
        }
        return body<T>()
    }
}

// code — машинный код ошибки API (например, email_not_verified), message — текст для UI.
class ApiException(message: String, val code: String = "") : Exception(message)
