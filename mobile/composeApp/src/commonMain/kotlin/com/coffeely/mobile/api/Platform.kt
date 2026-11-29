package com.coffeely.mobile.api

// Платформа и версия сборки для реестра обновлений. versionCode — то, что
// сравнивает сервер: у Android он растёт с каждым коммитом, поэтому любая
// новая сборка больше установленной.
internal expect val platformName: String
internal expect val currentVersionCode: Int
internal expect val currentVersionName: String

// Время для отложенных напоминаний об обновлении (2 дня после «Позже»).
internal expect fun nowEpochMillis(): Long

// Версия для человека: в versionName лежит «0.1.0+<sha>», и хеш коммита в
// диалоге обновления выглядит мусором. Показываем базовую версию и сборку.
internal fun versionLabel(name: String, code: Int): String {
    val base = name.trim().substringBefore('+').trim()
    return if (base.isBlank()) "сборка $code" else "$base (сборка $code)"
}
