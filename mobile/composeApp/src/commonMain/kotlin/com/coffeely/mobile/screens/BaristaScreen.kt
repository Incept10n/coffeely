package com.coffeely.mobile.screens

// KDS-борда баристы (M9): заказы разложены по категориям статусов на одном экране,
// карточка светится цветом своей категории; при смене статуса карточка перемещается
// в другую категорию. Признак «новый · нет ответа» — это статус paid: первый ответ
// баристы всегда смена статуса (взять в работу / отменить), поэтому он синхронен
// между устройствами и перезапусками приложения без отдельного ack-поля.
// Realtime — WS канала точки, страховка — поллинг и тикер срочности (раз в 10 с:
// дедлайн переходит в «делать сейчас»/«промах» и без новых событий).

import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import com.coffeely.mobile.api.ApiClient
import com.coffeely.mobile.api.BaristaPointDto
import com.coffeely.mobile.api.BaristaShiftDto
import com.coffeely.mobile.api.BreakStateDto
import com.coffeely.mobile.api.QueueEntryDto
import com.coffeely.mobile.api.hhmm
import com.coffeely.mobile.api.statusKdsRu
import com.coffeely.mobile.api.urgencyRu
import com.coffeely.mobile.ui.PullRefresh
import com.coffeely.mobile.ui.ThemeModeButton
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch

// Цвета категорий борды: «тревожный» красный — новый/неотвеченный заказ,
// янтарный — в производстве, зелёный — готов, архив — без акцента (приглушён).
// Полупрозрачные подложки читаются и на светлой кремовой, и на тёмной теме.
private val KdsNew = Color(0xFFD32F2F)
private val KdsCooking = Color(0xFFE07B00)
private val KdsReady = Color(0xFF2E7D32)

private val KdsShape = RoundedCornerShape(18.dp)

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun BaristaScreen(api: ApiClient, onLogout: () -> Unit) {
    var entries by remember { mutableStateOf<List<QueueEntryDto>>(emptyList()) }
    var points by remember { mutableStateOf<List<BaristaPointDto>>(emptyList()) }
    var pointId by remember { mutableStateOf<String?>(null) }
    var error by remember { mutableStateOf<String?>(null) }
    var refreshing by remember { mutableStateOf(false) }
    var cancelCandidate by remember { mutableStateOf<QueueEntryDto?>(null) }
    var cancelEnabled by remember { mutableStateOf(false) }
    var showSchedule by remember { mutableStateOf(false) }
    var breakState by remember { mutableStateOf(BreakStateDto()) }
    var showBreakDialog by remember { mutableStateOf(false) }
    val scope = rememberCoroutineScope()

    // Точки на сегодня приходят из графика. Если бариста работает на двух
    // точках в один день, он выбирает активную вручную; сервер проверяет,
    // что точка действительно в его смене.
    suspend fun loadPoints() {
        api.baristaPoints().fold(
            { resp ->
                points = resp.points
                val current = pointId
                pointId = if (current != null && resp.points.any { it.id == current }) {
                    current
                } else {
                    resp.points.firstOrNull()?.id
                }
            },
            { error = it.message },
        )
    }

    suspend fun refresh() {
        val pid = pointId
        if (pid == null) {
            entries = emptyList()
            cancelEnabled = false
            breakState = BreakStateDto()
            return
        }
        api.queue(pid).fold(
            {
                entries = it.orders
                cancelEnabled = it.cancel_enabled
                breakState = it.breakState
                error = null
            },
            { error = it.message },
        )
    }

    fun refreshNow() {
        if (refreshing) return
        scope.launch {
            refreshing = true
            loadPoints()
            refresh()
            delay(500)
            refreshing = false
        }
    }

    fun selectPoint(id: String) {
        if (id == pointId) return
        pointId = id
        entries = emptyList()
        scope.launch { refresh() }
    }

    // Раз в минуту перечитываем график: смена могла начаться/закончиться,
    // а точка — смениться.
    LaunchedEffect(Unit) {
        while (true) {
            loadPoints()
            refresh()
            delay(60_000)
        }
    }

    // Realtime: подписка на канал выбранной точки; при обрыве — через 2 с.
    LaunchedEffect(pointId) {
        val pid = pointId ?: return@LaunchedEffect
        while (true) {
            runCatching {
                api.pointEvents(pid).collect { refresh() }
            }
            delay(2000)
        }
    }

    // Тикер срочности: дедлайн «скоро» → «делать сейчас» → «промах» движется и
    // без событий, карточки обязаны светиться вовремя.
    LaunchedEffect(Unit) {
        while (true) {
            delay(10_000)
            refresh()
        }
    }

    fun act(entry: QueueEntryDto, next: String, reason: String = "") {
        scope.launch {
            api.setStatus(entry.id, next, reason).fold(
                { refresh() },
                { error = it.message; refresh() }, // 409 bad_transition — борда сходится сама
            )
        }
    }

    // Категории: активные по ходу производства, закрытые — архив дня.
    val fresh = entries.filter { it.status == "paid" }
    val cooking = entries.filter { it.status == "in_production" }
    val readyList = entries.filter { it.status == "ready" }
    val archive = entries.filter {
        it.status == "given_out" || it.status == "cancelled" || it.status == "utilized"
    }

    // Пульс категории «новые»: один общий на всю борду.
    val pulse = if (fresh.isEmpty()) 1f else rememberNewPulse()

    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text("Бариста · борда") },
                actions = {
                    ThemeModeButton()
                    TextButton(onClick = onLogout) { Text("Выйти") }
                },
            )
        },
    ) { padding ->
        PullRefresh(
            refreshing = refreshing,
            onRefresh = { refreshNow() },
            modifier = Modifier.fillMaxSize().padding(padding),
        ) {
        LazyColumn(
            Modifier.fillMaxSize().padding(horizontal = 16.dp, vertical = 12.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            error?.let {
                item {
                    Text(it, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
                }
            }

            item {
                KdsPointBar(
                    points = points,
                    selectedId = pointId,
                    onSelect = ::selectPoint,
                    onOpenSchedule = { showSchedule = true },
                )
            }

            // Перерыв — не статус заказа, а состояние точки. Пока он активен,
            // гости видят точку закрытой и сколько минут осталось.
            if (pointId != null) {
                item {
                    KdsBreakBar(
                        state = breakState,
                        onStart = { showBreakDialog = true },
                        onEnd = {
                            pointId?.let { pid ->
                                scope.launch {
                                    api.endBreak(pid).fold(
                                        { breakState = it; refresh() },
                                        { error = it.message },
                                    )
                                }
                            }
                        },
                    )
                }
            }

            item {
                KdsSectionHeader("НОВЫЕ · НЕТ ОТВЕТА", fresh.size, KdsNew, glow = fresh.isNotEmpty(), pulse = pulse)
            }
            if (fresh.isEmpty()) item { MutedNote("— пока тихо") }
            items(fresh, key = { it.id }) { entry ->
                KdsCard(entry, pulse, Modifier.animateItem(), ::act, cancelEnabled) { cancelCandidate = it }
            }

            item {
                KdsSectionHeader("В РАБОТЕ", cooking.size, KdsCooking, glow = cooking.isNotEmpty())
            }
            if (cooking.isEmpty()) item { MutedNote("— пусто") }
            items(cooking, key = { it.id }) { entry ->
                KdsCard(entry, 1f, Modifier.animateItem(), ::act, cancelEnabled) { cancelCandidate = it }
            }

            item {
                KdsSectionHeader("ГОТОВО · К ВЫДАЧЕ", readyList.size, KdsReady, glow = readyList.isNotEmpty())
            }
            if (readyList.isEmpty()) item { MutedNote("— пусто") }
            items(readyList, key = { it.id }) { entry ->
                KdsCard(entry, 1f, Modifier.animateItem(), ::act, cancelEnabled) { cancelCandidate = it }
            }

            item {
                KdsSectionHeader("АРХИВ ЗА ДЕНЬ", archive.size, accent = null)
            }
            if (archive.isEmpty()) {
                item { MutedNote("— закрытых заказов пока нет") }
            } else {
                // Итог архива сразу отвечает на вопрос «что было с заказами»:
                // выдан / отменён / утилизирован, а не просто «20 закрытых».
                val given = archive.count { it.status == "given_out" }
                val cancelled = archive.count { it.status == "cancelled" }
                val utilized = archive.count { it.status == "utilized" }
                item {
                    MutedNote(
                        "выдано $given · отменено $cancelled · утилизировано $utilized" +
                            " · у каждого заказа статус в карточке",
                    )
                }
            }
            items(archive, key = { it.id }) { entry ->
                KdsCard(entry, 1f, Modifier.animateItem(), ::act, cancelEnabled) { cancelCandidate = it }
            }
        }
        }
    }

    // Отмена — второй ответ на заказ. Владелец включает её в настройках
    // кофейни; причина обязательна, иначе гость не поймёт, что случилось.
    cancelCandidate?.let { candidate ->
        CancelOrderDialog(
            candidate = candidate,
            onDismiss = { cancelCandidate = null },
            onConfirm = { reason ->
                cancelCandidate = null
                act(candidate, "cancelled", reason)
            },
        )
    }

    if (showBreakDialog) {
        BreakDurationDialog(
            onDismiss = { showBreakDialog = false },
            onPick = { minutes ->
                showBreakDialog = false
                pointId?.let { pid ->
                    scope.launch {
                        api.startBreak(pid, minutes).fold(
                            { breakState = it; refresh() },
                            { error = it.message },
                        )
                    }
                }
            },
        )
    }

    if (showSchedule) {
        BaristaScheduleDialog(api = api, onClose = { showSchedule = false })
    }
}

// Месячный график бариста: где и в какие часы он работает. Данные отдаёт
// владелец из кабинета; пустой месяц — смен нет.
@Composable
private fun BaristaScheduleDialog(api: ApiClient, onClose: () -> Unit) {
    var shifts by remember { mutableStateOf<List<BaristaShiftDto>>(emptyList()) }
    var loading by remember { mutableStateOf(true) }
    var error by remember { mutableStateOf<String?>(null) }

    LaunchedEffect(Unit) {
        api.baristaShifts().fold(
            { shifts = it.shifts; error = null },
            { error = it.message },
        )
        loading = false
    }

    AlertDialog(
        onDismissRequest = onClose,
        title = { Text("Мои смены") },
        text = {
            Column(
                Modifier
                    .heightIn(max = 420.dp)
                    .verticalScroll(rememberScrollState()),
            ) {
                when {
                    loading -> CircularProgressIndicator()
                    shifts.isEmpty() -> Text("На этот месяц смен нет.")
                    else -> shifts.forEach { shift ->
                        Text(
                            "${ruDate(shift.work_date)} · ${shift.point_title}",
                            fontWeight = FontWeight.Bold,
                            style = MaterialTheme.typography.bodyMedium,
                        )
                        Text(
                            "${shift.starts_at}–${shift.ends_at}",
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                        Spacer(Modifier.height(8.dp))
                    }
                }
                error?.let {
                    Text(
                        it,
                        color = MaterialTheme.colorScheme.error,
                        style = MaterialTheme.typography.bodySmall,
                    )
                }
            }
        },
        confirmButton = {
            TextButton(onClick = onClose) { Text("Закрыть") }
        },
    )
}

// YYYY-MM-DD → DD.MM.YYYY для человеческого списка смен.
private fun ruDate(iso: String): String =
    if (iso.length == 10) {
        "${iso.substring(8, 10)}.${iso.substring(5, 7)}.${iso.substring(0, 4)}"
    } else {
        iso
    }

@Composable
private fun CancelOrderDialog(
    candidate: QueueEntryDto,
    onDismiss: () -> Unit,
    onConfirm: (String) -> Unit,
) {
    var reason by remember(candidate.id) { mutableStateOf("") }
    val trimmed = reason.trim()
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text("Отменить заказ №${candidate.number}?") },
        text = {
            Column {
                Text(
                    "Гость увидит «отменён» и причину. Отмена засчитывается как ответ баристы.",
                    style = MaterialTheme.typography.bodySmall,
                )
                Spacer(Modifier.height(12.dp))
                OutlinedTextField(
                    value = reason,
                    onValueChange = { if (it.length <= 500) reason = it },
                    label = { Text("Причина отмены (обязательно)") },
                    placeholder = { Text("например: закончилось молоко") },
                    minLines = 2,
                    isError = trimmed.isEmpty(),
                    modifier = Modifier.fillMaxWidth(),
                )
                if (trimmed.isEmpty()) {
                    Spacer(Modifier.height(4.dp))
                    Text(
                        "Без причины отменить нельзя.",
                        color = MaterialTheme.colorScheme.error,
                        style = MaterialTheme.typography.bodySmall,
                    )
                }
            }
        },
        confirmButton = {
            TextButton(
                onClick = { onConfirm(trimmed) },
                enabled = trimmed.isNotEmpty(),
            ) {
                Text("Отменить заказ")
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) { Text("Оставить") }
        },
    )
}

// KdsBreakBar — перерыв бариста. Пока он активен, точка закрыта для гостей:
// в приложении гость видит «до окончания перерыва осталось N минут».
@Composable
private fun KdsBreakBar(
    state: BreakStateDto,
    onStart: () -> Unit,
    onEnd: () -> Unit,
) {
    val active = state.active
    Surface(
        modifier = Modifier.fillMaxWidth(),
        shape = KdsShape,
        color = if (active) {
            KdsCooking.copy(alpha = 0.16f)
        } else {
            MaterialTheme.colorScheme.surfaceContainerHighest
        },
    ) {
        Row(
            modifier = Modifier.padding(horizontal = 14.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Column(Modifier.weight(1f)) {
                Text(
                    if (active) "Точка на перерыве" else "Точка открыта",
                    fontWeight = FontWeight.Bold,
                    style = MaterialTheme.typography.bodyMedium,
                )
                if (active) {
                    // Две короткие строки вместо одной длинной: на узком экране
                    // «осталось 30 мин · до 14:30» переносилось посреди фразы
                    // и выглядело криво.
                    Text(
                        "осталось ${breakMinutesLeft(state.seconds_left)}",
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                    Text(
                        "до ${hhmm(state.ends_at)}",
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                } else {
                    Text(
                        "Гости могут оформлять заказы",
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }
            if (active) {
                TextButton(onClick = onEnd) { Text("Выйти") }
            } else {
                Button(onClick = onStart) { Text("Перерыв") }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun BreakDurationDialog(
    onDismiss: () -> Unit,
    onPick: (Int) -> Unit,
) {
    var minutes by remember { mutableStateOf("15") }
    val value = minutes.toIntOrNull()
    val valid = value != null && value in 1..240
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text("Уйти на перерыв") },
        text = {
            Column {
                Text(
                    "Точка закроется для гостей. В приложении будет «перерыв, " +
                        "осталось N минут» с обратным отсчётом.",
                    style = MaterialTheme.typography.bodySmall,
                )
                Spacer(Modifier.height(12.dp))
                OutlinedTextField(
                    value = minutes,
                    onValueChange = { raw ->
                        if (raw.length <= 3 && raw.all { it.isDigit() }) minutes = raw
                    },
                    label = { Text("На сколько минут") },
                    singleLine = true,
                    isError = !valid,
                    modifier = Modifier.fillMaxWidth(),
                )
                Spacer(Modifier.height(8.dp))
                // Быстрые варианты переносятся на следующую строку: в узком
                // диалоге пять кнопок в Row обрезали «30», и последний вариант
                // выглядел сломанным. Чипы укладываются сами.
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    listOf(5, 10, 15, 20, 30).forEach { m ->
                        FilterChip(
                            selected = minutes == m.toString(),
                            onClick = { minutes = m.toString() },
                            label = { Text("$m мин") },
                        )
                    }
                }
                Text(
                    "Можно выйти с перерыва раньше — кнопкой «Выйти».",
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        },
        confirmButton = {
            TextButton(onClick = { value?.let(onPick) }, enabled = valid) {
                Text("Уйти на перерыв")
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) { Text("Отмена") }
        },
    )
}

private fun breakMinutesLeft(seconds: Long): String {
    val minutes = ((seconds.coerceAtLeast(0) + 59) / 60).toInt().coerceAtLeast(1)
    return "$minutes мин"
}

// rememberNewPulse — дышащая альфа: рамка и метка «новый» светятся-мигают,
// пока бариста не ответил на заказ.
@Composable
private fun rememberNewPulse(): Float {
    val transition = rememberInfiniteTransition(label = "kds-pulse")
    val alpha by transition.animateFloat(
        initialValue = 0.35f,
        targetValue = 1f,
        animationSpec = infiniteRepeatable(tween(650), RepeatMode.Reverse),
        label = "kds-pulse-alpha",
    )
    return alpha
}

// KdsPointBar — точка (или несколько точек) сегодняшней смены. График может
// вести баристу на разные точки; активную он выбирает сам, сервер проверяет
// доступ по смене.
@Composable
private fun KdsPointBar(
    points: List<BaristaPointDto>,
    selectedId: String?,
    onSelect: (String) -> Unit,
    onOpenSchedule: () -> Unit,
) {
    if (points.isEmpty()) {
        Surface(
            modifier = Modifier.fillMaxWidth(),
            shape = KdsShape,
            color = MaterialTheme.colorScheme.surfaceVariant,
        ) {
            Column(Modifier.padding(14.dp)) {
                Text("На сегодня смен нет", fontWeight = FontWeight.Bold)
                Text(
                    "Владелец задаёт график в кабинете. Если вы должны работать — " +
                        "попросите добавить смену на сегодня.",
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                TextButton(onClick = onOpenSchedule) { Text("Мои смены") }
            }
        }
        return
    }
    Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Text(
                if (points.size > 1) "Точка смены — выберите, где работаете" else "Ваша смена",
                style = MaterialTheme.typography.labelLarge,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.weight(1f),
            )
            TextButton(onClick = onOpenSchedule) { Text("Мои смены") }
        }
        Row(
            modifier = Modifier.fillMaxWidth().horizontalScroll(rememberScrollState()),
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            points.forEach { point ->
                val selected = point.id == selectedId
                Surface(
                    modifier = Modifier.clickable { onSelect(point.id) },
                    shape = RoundedCornerShape(14.dp),
                    color = if (selected) {
                        MaterialTheme.colorScheme.primary
                    } else {
                        MaterialTheme.colorScheme.surfaceContainerHighest
                    },
                    contentColor = if (selected) {
                        MaterialTheme.colorScheme.onPrimary
                    } else {
                        MaterialTheme.colorScheme.onSurfaceVariant
                    },
                ) {
                    Column(Modifier.padding(horizontal = 14.dp, vertical = 10.dp)) {
                        Text(
                            point.title,
                            style = MaterialTheme.typography.labelLarge,
                            fontWeight = FontWeight.Bold,
                        )
                        if (point.shift_start.isNotBlank() && point.shift_end.isNotBlank()) {
                            Text(
                                "${point.shift_start}–${point.shift_end}",
                                style = MaterialTheme.typography.bodySmall,
                            )
                        }
                    }
                }
            }
        }
    }
}

// KdsSectionHeader — заголовок категории с количеством и светящейся меткой.
@Composable
private fun KdsSectionHeader(
    title: String,
    count: Int,
    accent: Color?,
    glow: Boolean = false,
    pulse: Float = 1f,
) {
    val muted = MaterialTheme.colorScheme.onSurface.copy(alpha = 0.55f)
    Row(
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        if (accent != null) {
            val dot = if (glow) accent.copy(alpha = pulse) else accent.copy(alpha = 0.35f)
            Box(Modifier.size(10.dp).background(dot, CircleShape))
        }
        Text(
            "$title · $count",
            style = MaterialTheme.typography.labelLarge,
            fontWeight = FontWeight.Bold,
            color = if (glow && accent != null) accent else muted,
        )
    }
}

// KdsCard — карточка заказа: цвет категории, срочность дедлайна, переход статуса.
@Composable
private fun KdsCard(
    entry: QueueEntryDto,
    pulse: Float,
    modifier: Modifier = Modifier,
    onAct: (QueueEntryDto, String) -> Unit,
    cancelEnabled: Boolean,
    onCancel: (QueueEntryDto) -> Unit,
) {
    val closed = entry.status in setOf("given_out", "cancelled", "utilized")
    // «Отменить» — только пока окно выдачи не истекло. После истечения это уже
    // утилизация: отдельное действие, без диалога причины.
    val canCancel = entry.status in setOf("paid", "in_production", "ready") &&
        cancelEnabled && (entry.status != "ready" || entry.pickup_seconds_left > 0)
    val canUtilize = entry.status == "ready" && entry.pickup_seconds_left <= 0
    val accent = when (entry.status) {
        "paid" -> KdsNew
        "in_production" -> KdsCooking
        "ready" -> KdsReady
        else -> null // архив: приглушённая карточка без рамки
    }
    val container = when {
        accent == null -> MaterialTheme.colorScheme.surfaceVariant.copy(alpha = 0.45f)
        else -> accent.copy(alpha = 0.13f)
    }
    // Рамка нового заказа мигает — «светится», пока на него не ответили.
    val border = when {
        accent == null -> Color.Transparent
        entry.status == "paid" -> accent.copy(alpha = pulse)
        else -> accent
    }
    val muted = MaterialTheme.colorScheme.onSurface.copy(alpha = 0.55f)

    Card(
        modifier = modifier.fillMaxWidth().border(2.dp, border, KdsShape),
        shape = KdsShape,
        colors = CardDefaults.cardColors(containerColor = container),
        elevation = CardDefaults.cardElevation(defaultElevation = if (closed) 0.dp else 2.dp),
    ) {
        Column(Modifier.padding(14.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Text(
                    "№${entry.number}",
                    style = MaterialTheme.typography.headlineSmall,
                    fontWeight = FontWeight.Bold,
                    modifier = Modifier.weight(1f),
                )
                when {
                    // В архиве главное — чем закончился заказ. Раньше статус был
                    // спрятан в конце серой строки; теперь это цветная метка.
                    closed -> Text(
                        statusKdsRu(entry.status),
                        color = outcomeColor(entry.status),
                        style = MaterialTheme.typography.labelMedium,
                        fontWeight = FontWeight.Bold,
                    )
                    entry.urgency.isNotEmpty() -> Text(
                        urgencyRu(entry.urgency),
                        color = urgencyColor(entry.urgency),
                        style = MaterialTheme.typography.labelMedium,
                        fontWeight = FontWeight.Bold,
                    )
                }
            }
            if (closed) {
                Text(
                    "окно выдачи ${hhmm(entry.pickup_slot_start)}–${hhmm(entry.pickup_slot_end)}",
                    style = MaterialTheme.typography.bodySmall,
                    color = muted,
                )
            } else {
                Text(
                    "начать готовить к ${hhmm(entry.deadline_at)} · " +
                        "готов к ${hhmm(entry.pickup_slot_start)} · ${statusKdsRu(entry.status)}",
                    style = MaterialTheme.typography.bodySmall,
                    color = muted,
                )
            }
            if (entry.status == "ready") {
                Text(
                    if (entry.pickup_seconds_left > 0) {
                        "забрать до ${hhmm(entry.pickup_deadline_at)} · " +
                            "осталось ${pickupCountdown(entry.pickup_seconds_left)}"
                    } else {
                        "окно выдачи истекло — заказ можно утилизировать"
                    },
                    style = MaterialTheme.typography.bodySmall,
                    fontWeight = FontWeight.Medium,
                    color = if (entry.pickup_seconds_left > 0) KdsReady else MaterialTheme.colorScheme.error,
                )
            }
            if (entry.status == "cancelled" && entry.cancel_reason.isNotBlank()) {
                Text(
                    "причина: ${entry.cancel_reason}",
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.error,
                )
            }
            if (entry.status == "utilized") {
                Text(
                    "гость не забрал заказ за 10 минут",
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            if (entry.status == "paid" && entry.accept_by_at.isNotBlank()) {
                Text(
                    "взять в работу к ${hhmm(entry.accept_by_at)}",
                    style = MaterialTheme.typography.bodySmall,
                    color = urgencyColor("now"),
                    fontWeight = FontWeight.Medium,
                )
            }
            if (entry.items.isNotEmpty()) {
                Spacer(Modifier.height(4.dp))
                Text(
                    entry.items.joinToString { item ->
                        val addons = if (item.addons.isEmpty()) {
                            ""
                        } else {
                            " (" + item.addons.joinToString { it.title } + ")"
                        }
                        "${item.title} ×${item.qty}$addons"
                    },
                    style = MaterialTheme.typography.bodyMedium,
                    color = if (closed) muted else Color.Unspecified,
                )
            }
            Spacer(Modifier.height(10.dp))
            when (entry.status) {
                "paid" -> Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    Button(onClick = { onAct(entry, "in_production") }, Modifier.fillMaxWidth()) {
                        Text("Взять в работу")
                    }
                    if (canCancel) {
                        TextButton(onClick = { onCancel(entry) }) { Text("Отменить") }
                    }
                }
                "in_production" -> Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    Button(onClick = { onAct(entry, "ready") }, Modifier.fillMaxWidth()) {
                        Text("Готов")
                    }
                    Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        // Ошибочно нажатый «Готов» возвращает заказ в работу.
                        TextButton(onClick = { onAct(entry, "paid") }) { Text("← Вернуть") }
                        if (canCancel) {
                            TextButton(onClick = { onCancel(entry) }) { Text("Отменить") }
                        }
                    }
                }
                "ready" -> Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    // Главная кнопка всегда на всю ширину: раньше «Выдан» делил
                    // строку с «Вернуть» и «Утилизировать» и сжимался в кашу.
                    Button(onClick = { onAct(entry, "given_out") }, Modifier.fillMaxWidth()) {
                        Text("Выдан")
                    }
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        TextButton(
                            onClick = { onAct(entry, "in_production") },
                            modifier = Modifier.weight(1f),
                        ) {
                            Text("← Вернуть")
                        }
                        when {
                            canUtilize -> TextButton(
                                onClick = { onAct(entry, "utilized") },
                                modifier = Modifier.weight(1f),
                            ) {
                                Text("Утилизировать", color = MaterialTheme.colorScheme.error)
                            }
                            canCancel -> TextButton(
                                onClick = { onCancel(entry) },
                                modifier = Modifier.weight(1f),
                            ) {
                                Text("Отменить")
                            }
                        }
                    }
                }
                "given_out", "utilized" -> TextButton(onClick = { onAct(entry, "ready") }) {
                    Text("← Вернуть к выдаче")
                }
                "cancelled" -> TextButton(onClick = { onAct(entry, "paid") }) {
                    Text("← Вернуть в работу")
                }
            }
        }
    }
}

@Composable
private fun MutedNote(text: String) {
    Text(
        text,
        style = MaterialTheme.typography.bodySmall,
        color = MaterialTheme.colorScheme.onSurface.copy(alpha = 0.5f),
    )
}

// Цвет итога закрытого заказа: выдан — зелёный, отменён — красный,
// утилизирован — коричневый (не вина баристы, но и не выдача).
private fun outcomeColor(status: String): Color = when (status) {
    "given_out" -> KdsReady
    "cancelled" -> KdsNew
    "utilized" -> Color(0xFF6F4E37)
    else -> Color.Unspecified
}

private fun urgencyColor(urgency: String): Color = when (urgency) {
    "overdue" -> Color(0xFFB3261E)
    "now" -> Color(0xFFB26A00)
    "soon" -> Color(0xFF6F4E37)
    else -> Color(0xFF2E7D32)
}

// pickupCountdown — остаток окна выдачи в виде «M:SS».
private fun pickupCountdown(seconds: Long): String {
    val s = seconds.coerceAtLeast(0)
    return "${s / 60}:${(s % 60).toString().padStart(2, '0')}"
}
