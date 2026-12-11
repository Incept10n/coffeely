package com.coffeely.mobile.push

import android.Manifest
import android.app.Activity
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import com.coffeely.mobile.BuildConfig
import com.coffeely.mobile.MainActivity
import com.coffeely.mobile.api.ApiClient
import com.google.firebase.FirebaseApp
import com.google.firebase.FirebaseOptions
import com.google.firebase.messaging.FirebaseMessaging
import com.google.firebase.messaging.RemoteMessage
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch
import kotlinx.coroutines.withTimeoutOrNull
import kotlin.coroutines.resume
import kotlin.coroutines.suspendCoroutine

/**
 * Android-часть push: инициализация Firebase, токен устройства, разрешение
 * Android 13+ и локальное уведомление для случая «приложение на экране».
 *
 * FirebaseApp инициализируется вручную из BuildConfig, без google-services.json
 * и плагина: сборка без FCM-конфига продолжает работать (push просто выключен),
 * а не падает на этапе Gradle.
 */
object PushAndroid {
    private const val CHANNEL_ID = "orders"
    private const val CHANNEL_NAME = "Заказы"
    private const val EXTRA_ORDER_NUMBER = "coffeely_order_number"

    private var appContext: Context? = null
    private var api: ApiClient? = null
    private var requestPermission: (() -> Unit)? = null
    // Спрашиваем разрешение один раз за запуск процесса: повторные диалоги
    // после каждого входа раздражают сильнее, чем отсутствие пушей.
    private var permissionAsked = false
    // Последний полученный токен: при выходе из аккаунта его нужно отозвать,
    // а Firebase отдаёт токен асинхронно — ждать этого уже поздно.
    private var lastToken: String? = null
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main)

    /** Вызывается из MainActivity: контекст, канал и разрешение. */
    fun install(activity: Activity, permissionLauncher: () -> Unit) {
        appContext = activity.applicationContext
        requestPermission = permissionLauncher
        ensureFirebase(activity.applicationContext)
        ensureChannel(activity.applicationContext)
    }

    fun requestPermission() {
        val ctx = appContext ?: return
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU) return
        val granted = ctx.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) ==
            PackageManager.PERMISSION_GRANTED
        if (granted || permissionAsked) return
        permissionAsked = true
        requestPermission?.invoke()
    }

    fun onLoggedIn(api: ApiClient) {
        this.api = api
        syncToken()
    }

    /** Токен из Firebase → на сервер. Без входа и без конфига — ничего не делаем. */
    fun syncToken() {
        val ctx = appContext ?: return
        if (!firebaseReady(ctx)) return
        FirebaseMessaging.getInstance().token.addOnCompleteListener { task ->
            val token = if (task.isSuccessful) task.result else null
            if (!token.isNullOrBlank()) {
                lastToken = token
                sendToken(token)
            }
        }
    }

    /** Новый токен от провайдера (переустановка, очистка данных). */
    fun onNewToken(token: String) {
        if (token.isNotBlank()) {
            lastToken = token
            sendToken(token)
        }
    }

    /**
     * Выход из аккаунта. Вызывается из корутины и ждёт ответа сервера:
     * сессия очищается только после того, как токен отозван.
     */
    suspend fun forget() {
        val currentApi = api ?: return
        api = null
        // Ограничение по времени: без сети выход не должен висеть.
        withTimeoutOrNull(3000) {
            val token = lastToken ?: fetchToken() ?: return@withTimeoutOrNull
            currentApi.unregisterDevice(token)
        }
        lastToken = null
    }

    private suspend fun fetchToken(): String? = suspendCoroutine { cont ->
        FirebaseMessaging.getInstance().token.addOnCompleteListener { task ->
            cont.resume(if (task.isSuccessful) task.result else null)
        }
    }

    /**
     * Уведомление, когда приложение на переднем плане. В фоне его рисует
     * система по notification-полю FCM, и этот код не вызывается.
     */
    fun onMessage(message: RemoteMessage) {
        val ctx = appContext ?: return
        val title = message.notification?.title ?: message.data["title"]
        val body = message.notification?.body ?: message.data["body"]
        if (title.isNullOrBlank() && body.isNullOrBlank()) return
        // В payload только публичный номер: внутренний UUID в Google не уходит.
        val number = message.data["number"].orEmpty()
        post(ctx, title.orEmpty(), body.orEmpty(), number)
    }

    /** Номер заказа из тапа по уведомлению (данные приходят extras'ами в интент). */
    fun orderNumberFromIntent(intent: Intent?): String? {
        intent ?: return null
        val number = intent.getStringExtra(EXTRA_ORDER_NUMBER)
            ?: intent.getStringExtra("order_number")
        intent.removeExtra(EXTRA_ORDER_NUMBER)
        return number?.takeIf { it.isNotBlank() }
    }

    // --- внутреннее ---

    private fun sendToken(token: String) {
        val currentApi = api ?: return
        if (BuildConfig.FCM_PROJECT_ID.isBlank()) return
        scope.launch {
            currentApi.registerDevice(
                token = token,
                provider = "fcm",
                platform = "android",
                appVersion = BuildConfig.VERSION_NAME,
                deviceModel = Build.MODEL.orEmpty(),
            )
        }
    }

    private fun firebaseReady(ctx: Context): Boolean {
        ensureFirebase(ctx)
        return FirebaseApp.getApps(ctx).isNotEmpty()
    }

    private fun ensureFirebase(ctx: Context) {
        if (FirebaseApp.getApps(ctx).isNotEmpty()) return
        // Все четыре значения обязательны; пусто — push в этой сборке выключен.
        if (BuildConfig.FCM_PROJECT_ID.isBlank() || BuildConfig.FCM_APP_ID.isBlank() ||
            BuildConfig.FCM_API_KEY.isBlank() || BuildConfig.FCM_SENDER_ID.isBlank()
        ) {
            return
        }
        val options = FirebaseOptions.Builder()
            .setProjectId(BuildConfig.FCM_PROJECT_ID)
            .setApplicationId(BuildConfig.FCM_APP_ID)
            .setApiKey(BuildConfig.FCM_API_KEY)
            .setGcmSenderId(BuildConfig.FCM_SENDER_ID)
            .build()
        runCatching { FirebaseApp.initializeApp(ctx, options) }
    }

    private fun ensureChannel(ctx: Context) {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O) return
        val manager = ctx.getSystemService(NotificationManager::class.java) ?: return
        if (manager.getNotificationChannel(CHANNEL_ID) != null) return
        val channel = NotificationChannel(CHANNEL_ID, CHANNEL_NAME, NotificationManager.IMPORTANCE_HIGH).apply {
            description = "Готовность заказа и его отмена"
            enableVibration(true)
            enableLights(true)
        }
        manager.createNotificationChannel(channel)
    }

    private fun post(ctx: Context, title: String, body: String, orderNumber: String) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
            ctx.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) !=
            PackageManager.PERMISSION_GRANTED
        ) {
            return
        }
        val intent = Intent(ctx, MainActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
            if (orderNumber.isNotBlank()) putExtra(EXTRA_ORDER_NUMBER, orderNumber)
        }
        val pending = PendingIntent.getActivity(
            ctx,
            orderNumber.hashCode(),
            intent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        val notification = NotificationCompat.Builder(ctx, CHANNEL_ID)
            .setSmallIcon(com.coffeely.mobile.R.drawable.ic_notification)
            .setContentTitle(title)
            .setContentText(body)
            .setStyle(NotificationCompat.BigTextStyle().bigText(body))
            .setPriority(NotificationCompat.PRIORITY_HIGH)
            .setAutoCancel(true)
            .setContentIntent(pending)
            .build()
        runCatching {
            NotificationManagerCompat.from(ctx)
                .notify(orderNumber.ifBlank { "coffeely" }.hashCode(), notification)
        }
    }
}

actual object Push {
    actual fun onLoggedIn(api: ApiClient) = PushAndroid.onLoggedIn(api)
    actual fun sync() = PushAndroid.syncToken()
    actual fun requestPermission() = PushAndroid.requestPermission()
    actual suspend fun forget() = PushAndroid.forget()
}
