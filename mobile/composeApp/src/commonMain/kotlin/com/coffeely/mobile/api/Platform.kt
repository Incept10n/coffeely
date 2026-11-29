package com.coffeely.mobile.api

// Платформа и версия сборки для реестра обновлений. versionCode — то, что
// сравнивает сервер: у Android он растёт с каждым коммитом, поэтому любая
// новая сборка больше установленной.
internal expect val platformName: String
internal expect val currentVersionCode: Int
internal expect val currentVersionName: String

// Версия для человека: versionName меняется осознанно при релизе
// (mobile/version.properties). Номер сборки в интерфейсе не показываем —
// версия должна читаться как версия, а не как технический счётчик.
internal fun versionLabel(name: String, code: Int): String {
    val base = name.trim().substringBefore('+').trim()
    return base.ifBlank { code.toString() }
}
