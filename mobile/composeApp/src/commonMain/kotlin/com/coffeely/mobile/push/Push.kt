package com.coffeely.mobile.push

import com.coffeely.mobile.api.ApiClient
import kotlinx.coroutines.flow.MutableStateFlow

/**
 * Push-уведомления: единая точка для общего кода.
 *
 * Токен устройства получает провайдер (FCM), приложение отправляет его на
 * сервер; сервер шлёт уведомления о заказах. Всё, что специфично для Android,
 * лежит в androidMain/Push.android.kt — при появлении iOS меняется только
 * actual, общий код (экраны, ApiClient) остаётся.
 */
expect object Push {
    /** Пользователь вошёл: запоминаем ApiClient и отправляем токен на сервер. */
    fun onLoggedIn(api: ApiClient)

    /** Запросить токен заново (старт приложения, возврат из фона). */
    fun sync()

    /** Спросить разрешение на уведомления (Android 13+). Без него пушей нет. */
    fun requestPermission()

    /**
     * Выход из аккаунта: отвязать токен, чтобы уведомления не приходили.
     * Приостанавливается до ответа сервера: если очистить сессию раньше,
     * запрос уйдёт без авторизации и токен останется висеть на аккаунте.
     */
    suspend fun forget()
}

/**
 * Навигация по тапу уведомления. Экран заказа открывается из любого места
 * приложения — обработчик живёт в ClientFlow.
 *
 * Передаётся публичный номер заказа, а не внутренний UUID: UUID не уходит
 * в Google, поэтому приложение находит заказ в GET /orders по номеру.
 */
object PushNav {
    val pendingNumber = MutableStateFlow<String?>(null)

    fun open(number: String) {
        if (number.isNotBlank()) pendingNumber.value = number
    }

    fun consume(number: String) {
        if (pendingNumber.value == number) pendingNumber.value = null
    }
}
