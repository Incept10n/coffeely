# mobile — приложение coffeely (клиент + бариста)

Kotlin Multiplatform + Compose Multiplatform. Android — первый релиз, iOS — в течение полугода.

## Что уже есть

- Gradle-проект KMP (Kotlin 2.2, Compose Multiplatform 1.9, AGP 8.13) с модулем `composeApp`,
  Android-цель, minSdk 26 / target+compileSdk 36.
- Реальные флоу против бэкенда:
  - **клиент**: вход/регистрация → список кофеен с текущим ожиданием → меню → заказ
    (окно назначает точка, выбора «окошек» нет) → экран заказа с точным временем
    готовности и live-статусом → «Мои заказы». Кнопка «Регистрация» активна всегда:
    с пустыми полями она открывает окно регистрации (email + пароль);
  - **бариста**: KDS-очередь с дедлайнами и срочностью («делать сейчас»), кнопки
    «Взять в работу / Готов / Выдан», realtime по WebSocket.
- Сессия сохраняется на устройстве (SharedPreferences): при следующем запуске гость
  сразу видит свои заказы, access-токен продлевается по refresh.
- Тема coffeely (Material 3), выбор системная/светлая/тёмная — сохраняется на устройстве.
- **Карта точек** — вкладка «Точка на карте» на главном экране: Leaflet с тайлами
  Яндекс Карт рисует публичная страница сайта `/map`, приложение грузит её в WebView,
  передаёт точки через `window.coffeelyPoints` и получает клик по пину через JS-мост
  `coffeelyBridge`. Клик открывает карточку с адресом владельца и кнопкой
  «Выбрать кофейню». На карте есть кнопка «Найти меня»: по нажатию спрашивается
  разрешение Android и рисуется точка с кругом точности. Ключ Tiles API живёт в
  бандле сайта, в APK его нет. В диалоге «О программе» (бургер-меню) —
  обязательная ссылка на условия Яндекс Карт.
- **Главный экран**: в шапке только бургер-меню и две области — «Точка на карте»
  и «Список точек». В бургер-меню: «Найти точки» (возврат на главный экран),
  «Мои заказы», «О программе», тема и выход. Меню закрывается тапом мимо панели
  и системной «назад»; эта же кнопка ведёт на шаг назад по экранам (заказ →
  список, меню точки → список точек).
- **Меню точки**: нижняя панель с ценой и «Заказать» видна всегда; пока корзина
  пуста — подсказка и неактивная кнопка. Напиток добавляется кнопкой «Добавить»
  или тапом по карточке.

## Структура

```
composeApp/src/androidMain/  — MainActivity, манифест, SharedPreferences, BuildConfig.API_BASE_URL
composeApp/src/commonMain/
  api/ApiClient.kt           — Ktor-клиент: auth, точки с загрузкой, меню, заказы, KDS, WS
  api/Models.kt              — DTO API + подписи статусов/ожидания
  api/TokenStore.kt          — сессия (память + хранилище платформы)
  screens/LoginScreen.kt     — вход и регистрация
  screens/ClientScreens.kt   — точки → меню/заказ → статус → «мои заказы»
  screens/MapScreen.kt       — вкладка «Точка на карте»: WebView, карточка точки, «О программе»
  screens/MapWebView.kt      — expect-обёртка WebView (Android — androidMain)
  screens/BaristaScreen.kt   — KDS-очередь баристы
  ui/Theme.kt                — тема coffeely
  ui/YandexSignIn.kt         — кнопка «Войти с Яндексом» (expect; LoginSDK в androidMain)
gradle/libs.versions.toml    — версии всех зависимостей
```

## Как собрать .apk

Нужны **JDK 21** и Android SDK. JDK 27 не подходит: AGP 8.13 падает на
`JdkImageTransform` (`jlink` не находит сигнатуру сборки). Если системный JDK 27 —
поставь JDK 21 (например, в `~/.jdks`) и укажи его Gradle:

```sh
# ~/.gradle/gradle.properties (не в репозитории)
org.gradle.java.home=/home/incept1on/.jdks/jdk-21.0.13+9
```

SDK на этой машине — `/opt/android-sdk`; `mobile/local.properties` (в `.gitignore`):

```
sdk.dir=/opt/android-sdk
```

Сборка:

```sh
cd mobile
./gradlew :composeApp:assembleDebug
# результат: mobile/composeApp/build/outputs/apk/debug/composeApp-debug.apk
```

## Подпись и обновления (важно)

Любая сборка — и CI, и локальная — подписывается **одним** ключом `coffeely`
(RSA 4096, `CN=coffeely, O=Inceptech, OU=mobile, C=RU`,
SHA-256 `66:2E:4A:E3:...:4F:8C:70`, годен до 2054).
Иначе Android на обновлении говорит «app not installed as package conflicts with
an existing package»: подпись не совпала, и приложение надо удалять целиком.
Именно это и происходило, пока CI собирал `assembleDebug` — на каждом раннере
генерировался новый debug-ключ.

Ключ и пароли лежат **вне репозитория**: `~/.android-keys/coffeely/`
(`coffeely-release.jks` + `keystore.env`, права 600). Бэкап этого каталога обязателен:
потеря ключа = потеря возможности обновлять приложение у пользователей.
В CI те же данные — в секретах репозитория `ANDROID_KEYSTORE_BASE64`,
`ANDROID_KEYSTORE_PASSWORD`, `ANDROID_KEY_ALIAS`, `ANDROID_KEY_PASSWORD`.

Локально ключ подключается через `mobile/local.properties` (в `.gitignore`):

```
sdk.dir=/opt/android-sdk
coffeely.storeFile=/home/incept1on/.android-keys/coffeely/coffeely-release.jks
coffeely.storePassword=…
coffeely.keyAlias=coffeely
coffeely.keyPassword=…
```

Без этих строк сборка тоже пройдёт, но подпишется debug-ключом машины — такой APK
не обновится поверх APK с лендинга.

`versionCode` считается как число коммитов в `HEAD` и обеспечивает обычное
обновление поверх старой сборки, без сюрпризов с даунгрейдом. `versionName` —
то же число простым номером сборки (`58`). Отдельной семантической версии в
пилоте нет: каждая сборка считается релизом.

Переход на новый ключ (или смена ключа вообще) требует **один раз** удалить
приложение на устройстве — дальше обновления идут поверх.

## Обновление приложения изнутри приложения

Приложение само сообщает о новой версии и умеет блокировать вход со старой.
Сервер (реестр `app_versions`, `GET /app/version`) говорит, есть ли версия новее
и обязательна ли она; клиент показывает либо мягкий попап («Обновить» / «Позже»),
либо непроходимый экран «Нужно обновить приложение» (без «Позже»).

- Проверка — при старте и раз в 15 минут. Нет сети — приложение работает, но
  последняя полученная политика сохраняется: перезапуск без интернета
  блокировку не снимает.
- Скачивание — `DownloadManager` в приватный каталог приложения (прогресс в
  шторке, загрузка переживает закрытие попапа), сверка SHA-256, установка через
  `FileProvider` (разрешение `REQUEST_INSTALL_PACKAGES` в манифесте).
- Во время скачивания — короткая инструкция: нажать «Обновить», разрешить
  установку из этого источника, согласиться на проверку Play Protect
  (безопасно: APK подписан нашим ключом, сумма сверена с сервером).
- Файл после разрешения на установку не теряется: «Установить» ставит уже
  скачанный APK без повторной загрузки.
- Ручная проверка — бургер-меню → «О программе»: версия, «Проверить обновления»
  и возврат к попапу, если его закрыли «Позже».

Обязательность релиза задаёт CI по трейлеру `Force-Update: true` в сообщении
коммита; снять блокировку можно `PATCH /internal/admin/app-versions/{platform}/{code}`
с `{"mandatory":false}`. Полный протокол, аварийные сценарии и ограничения —
`docs/app-updates.md`.

### Как проверить обновление локально

```sh
# бэкенд с включённой админкой (dev-секрет)
cd backend && ADMIN_CRM_SECRET=dev-secret go run ./cmd/server
# APK для «новой версии» из debug-сборки (обновит то же приложение)
cd /tmp/opencode/apk && python3 -m http.server 8000
sha256sum coffeely.apk   # → sha256 в запросе

curl -X POST http://localhost:8080/internal/admin/app-versions \
  -H 'X-Admin-Secret: dev-secret' -H 'Content-Type: application/json' \
  -d '{"platform":"android","version_code":51,"version_name":"58",
       "download_url":"http://10.0.2.2:8000/coffeely.apk","sha256":"<sha>",
       "size_bytes":13070849,"mandatory":false,"changelog":"test"}'
```

`mandatory:true` включает блокирующий экран; `PATCH ... {"mandatory":false}`
возвращает мягкий попап. После проверки удалить записи:
`docker exec coffeely-db psql -U coffeely -d coffeely -c 'DELETE FROM app_versions;'`.

### Адрес API на сборке

Адрес зашивается в `BuildConfig.API_BASE_URL` (Gradle property `coffeely.apiBaseUrl`):

```sh
./gradlew :composeApp:assembleDebug                       # http://10.0.2.2:8080 (эмулятор)
./gradlew :composeApp:assembleDebug \
  -Pcoffeely.apiBaseUrl=https://coffeely.inceptech.ru/api # прод
```

CI (`.github/workflows/ci.yml`, job `apk`) собирает именно прод-сборку и выкладывает её
в S3: `https://s3.inceptech.ru/coffeely/coffeely.apk` (эту ссылку отдаёт лендинг).

### Адрес страницы карты

Карта — это страница сайта `/map`, которую приложение открывает в WebView. Адрес
зашивается в `BuildConfig.WEB_BASE_URL` (Gradle property `coffeely.webBaseUrl`),
по умолчанию `https://coffeely.inceptech.ru`:

```sh
# локальная проверка карты против dev-лендинга (vite или nginx на :5173)
./gradlew :composeApp:assembleDebug -Pcoffeely.webBaseUrl=http://10.0.2.2:5173
```

В WebView разрешена навигация только внутри своего origin; всё остальное
(«Открыть в Картах» и прочие ссылки) уходит в системный браузер.

### Вход через Яндекс ID

Кнопка «Войти с Яндексом» работает через Yandex LoginSDK 3.1.3. Ей нужен ClientID
приложения Яндекс OAuth — он попадает в манифест (`YANDEX_CLIENT_ID`) и в
`BuildConfig.YANDEX_CLIENT_ID`. Источники по убыванию приоритета:

```sh
# 1) Gradle property
./gradlew :composeApp:assembleDebug -Pcoffeely.yandexClientId=<ClientID>
# 2) mobile/local.properties (в .gitignore)
coffeely.yandexClientId=<ClientID>
# 3) env (так делает CI)
COFFEELY_YANDEX_CLIENT_ID=<ClientID> ./gradlew :composeApp:assembleRelease
```

Пусто — кнопки нет, вход остаётся email+пароль (сервер тоже сообщает через
`GET /auth/providers`, настроен ли Яндекс). ClientID — **не секрет**: он публичный,
секрет приложения живёт только в OpenBao на бэкенде.

В консоли oauth.yandex.ru для Android-приложения нужны package name
`com.coffeely.mobile` и SHA-256 ключа подписи — у нас один стабильный ключ для
debug и release (см. выше), поэтому отпечаток один.

### Push-уведомления (FCM)

Для локальной сборки с пушем нужны четыре публичных значения Firebase:
`Project ID`, `App ID`, `API key`, `Sender ID` (Project settings → General).
`google-services.json` не используется — `FirebaseApp` инициализируется вручную.

```sh
# 1) Gradle properties
./gradlew :composeApp:assembleDebug \
  -Pcoffeely.fcmProjectId=... -Pcoffeely.fcmAppId=... \
  -Pcoffeely.fcmApiKey=... -Pcoffeely.fcmSenderId=...
# 2) mobile/local.properties (в .gitignore)
coffeely.fcmProjectId=...
coffeely.fcmAppId=...
coffeely.fcmApiKey=...
coffeely.fcmSenderId=...
# 3) env (так делает CI)
COFFEELY_FCM_PROJECT_ID=... ./gradlew :composeApp:assembleRelease
```

Пусто — push в сборке выключен, приложение работает как обычно. Серверная часть
(сервисный аккаунт, OpenBao, Kubernetes) и полный протокол — `docs/push.md`.


Установка на подключённое устройство:
`/opt/android-sdk/platform-tools/adb install -r composeApp/build/outputs/apk/debug/composeApp-debug.apk`.

Релизная сборка с подписью: `./gradlew :composeApp:assembleRelease` (нужен keystore;
`*.keystore` в `.gitignore`). Пилот раздаётся debug-сборкой — ключ добавим перед сторовыми релизами.

## Быстрый старт на эмуляторе (пошагово)

### 1. Поднять бэкенд на хосте

```sh
cd backend
make dev-up       # Postgres в docker (если ещё не запущен)
make run          # сервер на :8080
```

Эмулятор видит хост-машину как `10.0.2.2`, поэтому дефолтный адрес уже правильный.

### 2. Собрать apk

```sh
cd mobile
./gradlew :composeApp:assembleDebug
```

### 3. Запустить эмулятор

Обычный запуск с окном:

```sh
source ~/.bashrc            # чтобы PATH видел emulator/adb
emulator -avd my_avd
```

Если падает/тормозит из-за GPU или Wayland (software rendering) — без окна:

```sh
emulator -avd my_avd -no-window -no-audio -no-boot-anim -gpu swiftshader_indirect
adb wait-for-device
adb shell getprop sys.boot_completed   # должно вернуть 1
```

### 4. Установить и открыть

```sh
adb install -r composeApp/build/outputs/apk/debug/composeApp-debug.apk
adb shell am start -n com.coffeely.mobile/.MainActivity
```

### 5. Тестовые аккаунты (dev-база засеяна через `cmd/seed`)

| Роль | Email | Пароль |
|---|---|---|
| клиент | `client@dev.coffeely` | `devpassword1` |
| бариста | `barista@dev.coffeely` | `devpassword1` |
| владелец (CRM) | `owner@dev.coffeely` | `devpassword1` |

### Полезное для управления эмулятором без окна

```sh
adb exec-out screencap -p > screen.png      # скриншот
adb shell input tap 540 1200                # тап по координатам
adb shell input text "client@dev.coffeely"  # ввод текста
adb shell input keyevent 4                  # «назад» (закрыть клавиатуру)
adb shell uiautomator dump /sdcard/ui.xml && adb shell cat /sdcard/ui.xml  # координаты элементов
adb logcat -d | grep -i coffeely            # логи приложения
```

## Роли в приложении

Один код, два флоу по роли пользователя:

- **client** — точки с ожиданием, меню, заказ без выбора окон, точное время готовности,
  live-статус, «мои заказы».
- **barista** — KDS: очередь с дедлайнами («№K7M2 — к 8:41, делать сейчас»),
  «взял в работу / готов / выдан», сводка промахов.

## Заметки

- Системные панели: приложение работает edge-to-edge (`enableEdgeToEdge` в `MainActivity`),
  цвет под полосами статуса и навигации даёт фон Compose-темы (крем/тёмный кофе).
  Не возвращать белый `windowBackground` и не убирать инсеты: нижние бары получают
  `navigationBarsPadding()`, полноэкранные формы — `safeDrawingPadding()` + `imePadding()`.
  Иначе три кнопки Android снова окажутся белой полосой поверх кнопки «Заказать».
- Палитра: `ui/Theme.kt` заполняет **все** слоты схемы Material 3. Незаполненные слоты
  берутся из baseline (фиолетовые) — так карточки и неактивные кнопки становились
  лавандовыми. Новый цвет добавлять в оба варианта (light/dark) сразу.
- Push: FCM, позже RuStore Push (сейчас статус обновляется по WebSocket + поллингу).
- Бариста привязывается к точке по коду приглашения.
- iOS-цель не включаем до отдельного решения (см. `docs/PLAN.md`).
