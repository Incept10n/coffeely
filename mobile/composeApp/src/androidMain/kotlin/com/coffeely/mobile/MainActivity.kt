package com.coffeely.mobile

import android.Manifest
import android.content.Intent
import android.graphics.Color
import android.os.Build
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.SystemBarStyle
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.result.contract.ActivityResultContracts
import com.coffeely.mobile.api.SessionStorage
import com.coffeely.mobile.push.PushAndroid
import com.coffeely.mobile.push.PushNav
import com.coffeely.mobile.ui.ThemePreference
import com.coffeely.mobile.ui.ThemeStorage
import com.coffeely.mobile.update.AndroidAppContext
import com.coffeely.mobile.update.UpdateStorage

class MainActivity : ComponentActivity() {
    // Разрешение на уведомления спрашиваем из Compose (после входа), но
    // лаунчер обязан быть зарегистрирован до STARTED — держим его здесь.
    private val notificationPermission =
        registerForActivityResult(ActivityResultContracts.RequestPermission()) { /* отказ не ломает приложение */ }

    override fun onCreate(savedInstanceState: Bundle?) {
        // Edge-to-edge: фон приложения уходит под системные панели, поэтому полосы
        // статуса и навигации больше не белеют поверх контента и не «съедают» текст.
        // Прозрачные панели + иконки по теме: тёмные на кремовом, светлые в dark mode.
        // Без этого на Android 15+ (targetSdk 36) панель навигации рисуется системой
        // белой поверх приложения: три кнопки сливаются с фоном, а кнопка «Заказать»
        // уезжает под них.
        enableEdgeToEdge(
            statusBarStyle = SystemBarStyle.auto(Color.TRANSPARENT, Color.TRANSPARENT),
            navigationBarStyle = SystemBarStyle.auto(Color.TRANSPARENT, Color.TRANSPARENT),
        )
        super.onCreate(savedInstanceState)
        // Хранилище сессии нужно до первого экрана: гость не логинится заново.
        SessionStorage.init(this)
        // Проверка обновлений: контекст для установщика и последняя политика
        // на случай офлайн-старта заблокированной версии.
        AndroidAppContext.init(this)
        UpdateStorage.init(this)
        // Тема — до первого кадра, иначе при тёмной теме мелькнёт кремовый фон.
        ThemeStorage.init(this)
        ThemePreference.restore()
        // Push: канал уведомлений, Firebase и запрос разрешения Android 13+.
        PushAndroid.install(this) {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                notificationPermission.launch(Manifest.permission.POST_NOTIFICATIONS)
            }
        }
        openOrderFrom(intent)
        setContent { App() }
    }

    // singleTop: тап по уведомлению при открытом приложении приходит сюда.
    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        openOrderFrom(intent)
    }

    private fun openOrderFrom(intent: Intent?) {
        PushAndroid.orderIdFromIntent(intent)?.let(PushNav::openOrder)
    }
}
