package com.coffeely.mobile.api

import com.coffeely.mobile.BuildConfig

// versionCode и versionName приходят из Gradle: versionCode = число коммитов
// в HEAD, versionName = версия релиза из mobile/version.properties. Сервер
// сравнивает versionCode, а versionName показывает пользователю; CI публикует
// оба значения в реестр сборок (/app/version) при загрузке APK.
internal actual val platformName: String = "android"
internal actual val currentVersionCode: Int = BuildConfig.VERSION_CODE
internal actual val currentVersionName: String = BuildConfig.VERSION_NAME
