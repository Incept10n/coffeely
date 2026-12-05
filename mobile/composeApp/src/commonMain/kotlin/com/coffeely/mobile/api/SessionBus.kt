package com.coffeely.mobile.api

import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.SharedFlow

// Событие «сессия закончилась». idle=true — истёк месячный срок без визитов,
// и приложение должно сказать об этом отдельным текстом, а не просто выкинуть.
data class SessionExpiredEvent(val idle: Boolean)

// Мостик между ApiClient (сетевой слой) и App (навигация). Событие buffered:
// если UI ещё не подписался, оно не потеряется.
object SessionBus {
    private val _expired = MutableSharedFlow<SessionExpiredEvent>(extraBufferCapacity = 1)
    val expired: SharedFlow<SessionExpiredEvent> = _expired

    fun notifyExpired(idle: Boolean) {
        _expired.tryEmit(SessionExpiredEvent(idle))
    }
}
