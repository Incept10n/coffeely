package com.coffeely.mobile.ui

import androidx.compose.runtime.Composable

/**
 * Системная кнопка «назад» в общем коде.
 *
 * На Android это `androidx.activity.compose.BackHandler` (actual в androidMain):
 * платформенный API из общего модуля не виден. Общая зависимость Compose
 * (`androidx.compose.ui.backhandler`) на Android-таргете не резолвится, поэтому
 * держим expect/actual, как и у Push.
 */
@Composable
expect fun PlatformBackHandler(enabled: Boolean, onBack: () -> Unit)
