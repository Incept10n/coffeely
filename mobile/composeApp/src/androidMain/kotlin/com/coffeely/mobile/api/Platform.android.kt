package com.coffeely.mobile.api

import com.coffeely.mobile.BuildConfig

// versionCode и versionName приходят из Gradle: versionCode = число коммитов
// в HEAD, versionName = база из mobile/version.properties + это же число
// (0.2.54). Сервер сравнивает versionCode, а versionName показывает
// пользователю; CI публикует оба значения в реестр сборок (/app/version).
internal actual val platformName: String = "android"
internal actual val currentVersionCode: Int = BuildConfig.VERSION_CODE
internal actual val currentVersionName: String = BuildConfig.VERSION_NAME
