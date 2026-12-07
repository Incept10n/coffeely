package com.coffeely.mobile

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import com.coffeely.mobile.api.ApiClient
import com.coffeely.mobile.api.SessionBus
import com.coffeely.mobile.api.TokenStore
import com.coffeely.mobile.api.UserDto
import com.coffeely.mobile.push.Push
import com.coffeely.mobile.screens.BaristaScreen
import com.coffeely.mobile.screens.ClientFlow
import com.coffeely.mobile.screens.LegalGate
import com.coffeely.mobile.screens.LoginScreen
import com.coffeely.mobile.screens.UpdateGate
import com.coffeely.mobile.ui.CoffeelyTheme
import kotlinx.coroutines.launch

@Composable
fun App() {
    var user by remember { mutableStateOf<UserDto?>(null) }
    var booting by remember { mutableStateOf(true) }
    var authNotice by remember { mutableStateOf<String?>(null) }
    val api = remember { ApiClient() }
    val scope = rememberCoroutineScope()

    fun logout() {
        // Сначала отвязываем устройство: после TokenStore.clear() запрос уже
        // не авторизуется, и токен остался бы висеть на аккаунте. Запрос
        // ограничен по времени, поэтому выход не зависает без сети.
        scope.launch {
            Push.forget()
            TokenStore.clear()
            user = null
        }
    }

    // ApiClient сам обновляет access-токен при 401. Когда refresh уже нельзя
    // использовать (месяц без визитов или отзыв), он очищает сессию и шлёт
    // событие — здесь возвращаем гостя на экран входа с человеческим текстом.
    LaunchedEffect(Unit) {
        SessionBus.expired.collect { event ->
            user = null
            authNotice = if (event.idle) {
                "Вы давно не заходили — прошло больше месяца. Пожалуйста, войдите снова."
            } else {
                "Сессия истекла — войдите снова."
            }
        }
    }

    // При старте поднимаем сохранённую сессию: гость сразу видит свои заказы.
    // ApiClient сам обновит истёкший access по refresh; если refresh просрочен,
    // SessionBus вернёт на экран входа с текстом «вы давно не заходили».
    LaunchedEffect(Unit) {
        TokenStore.restore()
        if (TokenStore.access != null) {
            api.me().onSuccess { user = it }
        }
        booting = false
    }

    CoffeelyTheme {
        // Фон тянем на всё окно, включая полосы статуса и навигации: системные панели
        // прозрачные (edge-to-edge), цвет под ними берётся отсюда — крем или тёмный,
        // без белой полосы под тремя кнопками Android.
        Surface(
            modifier = Modifier.fillMaxSize(),
            color = MaterialTheme.colorScheme.background,
        ) {
            // Обновление проверяется до входа: заблокированная версия не должна
            // даже дойти до логина, иначе гость решит, что «сервер сломался».
            UpdateGate(api) {
                val current = user
                when {
                    booting -> Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                        CircularProgressIndicator()
                    }

                    current == null -> LoginScreen(api, notice = authNotice) {
                        authNotice = null
                        user = it
                    }

                    else -> LegalGate(api) {
                        // Вошли: отдаём push-модулю клиент API и просим
                        // разрешение на уведомления (Android 13+).
                        LaunchedEffect(current.id) {
                            Push.onLoggedIn(api)
                            Push.requestPermission()
                        }
                        if (current.role == "barista") {
                            BaristaScreen(api, onLogout = ::logout)
                        } else {
                            ClientFlow(api, onLogout = ::logout)
                        }
                    }
                }
            }
        }
    }
}
