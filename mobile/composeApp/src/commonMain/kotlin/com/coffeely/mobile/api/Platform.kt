package com.coffeely.mobile.api

// Платформа и версия сборки для реестра обновлений. versionCode — то, что
// сравнивает сервер: у Android он растёт с каждым коммитом, поэтому любая
// новая сборка больше установленной.
internal expect val platformName: String
internal expect val currentVersionCode: Int
internal expect val currentVersionName: String

// User-Agent для всех запросов приложения. Нужен не только для логов: он
// попадает в доказательства согласия на документы (legal_acceptances.user_agent
// и письмо-подтверждение) — вместо дефолтного «ktor-client» должно быть видно
// приложение, версию сборки, ОС и модель устройства.
internal expect val platformUserAgent: String

// Версия для человека — просто номер сборки (число коммитов): 58, 59.
// Отдельной семантической версии в пилоте нет.
internal fun versionLabel(name: String, code: Int): String {
    val base = name.trim().substringBefore('+').trim()
    return base.ifBlank { code.toString() }
}
