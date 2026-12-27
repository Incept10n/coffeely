package com.coffeely.mobile.screens

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Checkbox
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import com.coffeely.mobile.api.ApiClient
import com.coffeely.mobile.api.LegalDocumentDto
import com.coffeely.mobile.api.LegalDocRef
import com.coffeely.mobile.api.LegalStatusDto
import kotlinx.coroutines.launch

// LegalGate не пускает внутрь приложения, пока пользователь не принял текущие
// редакции документов. Проверка идёт после входа и при каждом старте: если
// владелец продукта изменил текст и поднял версию, появится этот же экран.
@Composable
fun LegalGate(api: ApiClient, content: @Composable () -> Unit) {
    var status by remember { mutableStateOf<LegalStatusDto?>(null) }
    var loading by remember { mutableStateOf(true) }
    var error by remember { mutableStateOf<String?>(null) }
    var busy by remember { mutableStateOf(false) }
    // Отметки отдельные для каждого документа: согласие на ПД не смешано с офертой.
    var checkedKinds by remember { mutableStateOf(setOf<String>()) }
    var openDoc by remember { mutableStateOf<LegalDocumentDto?>(null) }
    var reloadKey by remember { mutableStateOf(0) }
    val scope = rememberCoroutineScope()

    LaunchedEffect(reloadKey) {
        loading = true
        error = null
        api.legalStatus().fold(
            { status = it },
            { error = it.message ?: "не удалось проверить документы" },
        )
        loading = false
    }

    fun open(kind: String) {
        scope.launch {
            api.legalDocument(kind).onSuccess { openDoc = it }
                .onFailure { error = it.message ?: "не удалось открыть документ" }
        }
    }

    fun accept() {
        val pending = status?.pending ?: return
        if (pending.isEmpty() || busy) return
        scope.launch {
            busy = true
            error = null
            api.acceptLegal(pending.map { LegalDocRef(it.kind, it.version) }).fold(
                {
                    status = it
                    checkedKinds = emptySet()
                },
                { error = it.message ?: "не удалось сохранить согласие" },
            )
            busy = false
        }
    }

    val pending = status?.pending.orEmpty()
    val firstConsent = status?.accepted.isNullOrEmpty()
    when {
        loading -> Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
            CircularProgressIndicator()
        }

        // Ошибка проверки не пропускает в приложение: иначе блокировку можно
        // было бы обойти сбоем сети. Даём повторить запрос.
        status == null -> Surface(
            modifier = Modifier.fillMaxSize(),
            color = MaterialTheme.colorScheme.background,
        ) {
            Column(
                modifier = Modifier
                    .fillMaxSize()
                    .padding(24.dp),
                verticalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                Text("Не удалось проверить документы", style = MaterialTheme.typography.headlineSmall)
                error?.let {
                    Text(
                        it,
                        color = MaterialTheme.colorScheme.error,
                        style = MaterialTheme.typography.bodySmall,
                    )
                }
                Button(
                    onClick = { reloadKey++ },
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    Text("Повторить")
                }
            }
        }

        pending.isNotEmpty() -> Surface(
            modifier = Modifier.fillMaxSize(),
            color = MaterialTheme.colorScheme.background,
        ) {
            Column(
                modifier = Modifier
                    .fillMaxSize()
                    .verticalScroll(rememberScrollState())
                    .padding(24.dp),
                verticalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                Text(
                    if (firstConsent) "Согласие с документами" else "Обновились документы",
                    style = MaterialTheme.typography.headlineSmall,
                )
                Text(
                    if (firstConsent) {
                        "Чтобы пользоваться приложением, прочитайте и примите документы."
                    } else {
                        "Мы изменили условия использования. Откройте документы и примите " +
                            "актуальные редакции, чтобы продолжить."
                    },
                    style = MaterialTheme.typography.bodyMedium,
                )
                pending.forEach { doc ->
                    Surface(
                        modifier = Modifier.fillMaxWidth(),
                        color = MaterialTheme.colorScheme.surfaceContainerHighest,
                        shape = MaterialTheme.shapes.medium,
                    ) {
                        Column(Modifier.padding(16.dp)) {
                            Text(doc.title, style = MaterialTheme.typography.titleMedium)
                            Text(
                                "Редакция ${doc.version} от ${doc.published_at}",
                                style = MaterialTheme.typography.bodySmall,
                            )
                            Spacer(Modifier.height(8.dp))
                            TextButton(onClick = { open(doc.kind) }) {
                                Text("Открыть документ")
                            }
                        }
                    }
                }
                // Явное согласие: отдельная галочка на каждый документ, без
                // всех отметок кнопка не активна. Тексты открываются выше.
                pending.forEach { doc ->
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Checkbox(
                            checked = doc.kind in checkedKinds,
                            onCheckedChange = { on ->
                                checkedKinds = if (on) checkedKinds + doc.kind else checkedKinds - doc.kind
                            },
                        )
                        Text(
                            legalConsentLabel(doc.kind),
                            style = MaterialTheme.typography.bodySmall,
                        )
                    }
                }
                error?.let {
                    Text(it, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
                }
                if (busy) {
                    CircularProgressIndicator()
                } else {
                    Button(
                        onClick = ::accept,
                        enabled = pending.isNotEmpty() && pending.all { it.kind in checkedKinds },
                        modifier = Modifier.fillMaxWidth(),
                    ) {
                        Text("Принимаю и продолжаю")
                    }
                }
            }
        }

        else -> content()
    }

    openDoc?.let { doc ->
        LegalDocDialog(doc = doc, onClose = { openDoc = null })
    }
}

// Подпись отдельной галочки согласия для каждого вида юридического документа.
internal fun legalConsentLabel(kind: String): String = when (kind) {
    "privacy" -> "Даю согласие на обработку персональных данных"
    "offer-guests" -> "Принимаю публичную оферту для клиентов"
    "offer-owners" -> "Принимаю публичную оферту для владельцев"
    else -> "Принимаю документ"
}

// Кнопка-ссылка на документ для формы регистрации: текст открывается в диалоге.
@Composable
fun LegalDocLink(api: ApiClient, kind: String, label: String) {
    var doc by remember { mutableStateOf<LegalDocumentDto?>(null) }
    val scope = rememberCoroutineScope()
    TextButton(onClick = {
        scope.launch {
            api.legalDocument(kind).onSuccess { doc = it }
        }
    }) {
        Text(label)
    }
    doc?.let { LegalDocDialog(doc = it, onClose = { doc = null }) }
}

@Composable
private fun LegalDocDialog(doc: LegalDocumentDto, onClose: () -> Unit) {
    AlertDialog(
        onDismissRequest = onClose,
        title = { Text(doc.title) },
        text = {
            Column(
                Modifier
                    .heightIn(max = 480.dp)
                    .verticalScroll(rememberScrollState()),
            ) {
                Text(
                    "Редакция ${doc.version} от ${doc.published_at}",
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Spacer(Modifier.height(12.dp))
                Text(legalPlainText(doc.content_md), style = MaterialTheme.typography.bodySmall)
            }
        },
        confirmButton = {
            TextButton(onClick = onClose) { Text("Закрыть") }
        },
    )
}

// Простое превращение Markdown в читаемый текст: в приложении не нужен
// полноценный рендерер, но заголовки, жирный шрифт и ссылки не должны
// выглядеть как исходник.
internal fun legalPlainText(md: String): String {
    val withoutTables = md.lineSequence()
        .filterNot { it.trim().matches(Regex("^\\|?[-:| ]+\\|?$")) }
        .joinToString("\n")
    return withoutTables
        .replace(Regex("(?m)^#{1,6}\\s*"), "")
        .replace("**", "")
        .replace("`", "")
        .replace(Regex("\\[([^\\]]+)]\\(([^)]+)\\)"), "$1 ($2)")
        .replace(Regex("\n{3,}"), "\n\n")
        .trim()
}
