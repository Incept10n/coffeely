package com.coffeely.mobile.api

import android.os.Build
import com.coffeely.mobile.BuildConfig

// versionCode и versionName приходят из Gradle и равны числу коммитов в HEAD:
// versionName — просто номер сборки (58), versionCode — он же для обновлений.
// Сервер сравнивает versionCode, versionName показывает пользователю;
// CI публикует оба значения в реестр сборок (/app/version).
internal actual val platformName: String = "android"
internal actual val currentVersionCode: Int = BuildConfig.VERSION_CODE
internal actual val currentVersionName: String = BuildConfig.VERSION_NAME
internal actual val platformUserAgent: String =
    "coffeely-android/${BuildConfig.VERSION_NAME} (Android ${Build.VERSION.RELEASE}; ${Build.MODEL})"
