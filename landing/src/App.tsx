import { useEffect, useState } from "react";
import type { FormEvent, ReactNode } from "react";
import AdminPanel from "./Admin";
import PointsMap from "./Map";
import type { MapPoint } from "./Map";

// APK публикуется CI-пайплайном в S3 (seaweedfs, https://s3.inceptech.ru).
// Объект перезаписывается каждой сборкой из main, поэтому ссылка стабильная.
const APK_URL = "https://s3.inceptech.ru/coffeely/coffeely.apk";
const CONTACT = "coffeely@inceptech.ru";

// API живёт на том же домене под префиксом /api (nginx срезает префикс).
const API = "/api";

// Кабинет владельца живёт на отдельном поддомене. На основном домене
// старые ссылки /owner* и /offer-owners редиректят туда; локально (localhost)
// пути работают как раньше, чтобы можно было разрабатывать без DNS.
const OWNER_ORIGIN = "https://owner.coffeely.inceptech.ru";
const PUBLIC_ORIGIN = "https://coffeely.inceptech.ru";
const ON_OWNER_HOST = window.location.hostname.startsWith("owner.");
const ON_PUBLIC_PROD =
  window.location.hostname === "coffeely.inceptech.ru" ||
  window.location.hostname === "www.coffeely.inceptech.ru";

function ownerHref(path: string): string {
  return ON_PUBLIC_PROD ? OWNER_ORIGIN + path : path;
}

function publicHref(path: string): string {
  return ON_OWNER_HOST ? PUBLIC_ORIGIN + path : path;
}

type Tokens = { access: string; refresh: string };
type User = { id: string; email: string; role: string };

const TOKEN_KEY = "coffeely.owner";

function loadTokens(): Tokens | null {
  try {
    const raw = localStorage.getItem(TOKEN_KEY);
    return raw ? (JSON.parse(raw) as Tokens) : null;
  } catch {
    return null;
  }
}
function saveTokens(t: Tokens) {
  localStorage.setItem(TOKEN_KEY, JSON.stringify(t));
}
function clearTokens() {
  localStorage.removeItem(TOKEN_KEY);
}

type ApiOpts = { method?: string; body?: unknown; token?: string | null };

// ApiError сохраняет машинный код: по нему фронт отличает просроченную сессию
// (session_expired) от обычной ошибки входа.
class ApiError extends Error {
  code: string;
  constructor(message: string, code = "") {
    super(message);
    this.code = code;
  }
}

// Один refresh на все параллельные 401: иначе три запроса кабинета ротируют
// токен одновременно, и второй старый refresh сработает как «reuse».
let refreshPromise: Promise<Tokens | null> | null = null;

function refreshTokens(): Promise<Tokens | null> {
  if (refreshPromise) return refreshPromise;
  refreshPromise = (async () => {
    const t = loadTokens();
    if (!t?.refresh) return null;
    try {
      const res = await fetch(API + "/auth/refresh", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ refresh_token: t.refresh }),
      });
      const data: unknown = await res.json().catch(() => ({}));
      if (!res.ok) {
        const err = data as { code?: unknown };
        const code = typeof err.code === "string" ? err.code : "";
        clearTokens();
        window.dispatchEvent(
          new CustomEvent("coffeely:session-expired", {
            detail: {
              idle: code === "session_expired",
              message:
                code === "session_expired"
                  ? "Вы давно не заходили — прошло больше месяца. Войдите снова."
                  : "Сессия истекла — войдите снова.",
            },
          }),
        );
        return null;
      }
      const tokens = (data as { tokens: { access_token: string; refresh_token: string } }).tokens;
      const fresh = authResponse(tokens);
      saveTokens(fresh);
      return fresh;
    } catch {
      return null;
    }
  })().finally(() => {
    refreshPromise = null;
  });
  return refreshPromise;
}

async function api<T>(path: string, opts: ApiOpts = {}): Promise<T> {
  // Берём актуальный access из localStorage: после refresh в другой вкладке
  // или параллельном запросе переданный вызывающим токен уже устарел.
  const token = opts.token ? (loadTokens()?.access ?? opts.token) : null;

  async function send(access: string | null) {
    return fetch(API + path, {
      method: opts.method ?? (opts.body ? "POST" : "GET"),
      headers: {
        "Content-Type": "application/json",
        ...(access ? { Authorization: `Bearer ${access}` } : {}),
      },
      body: opts.body ? JSON.stringify(opts.body) : undefined,
    });
  }

  let res = await send(token);
  if (res.status === 401 && token && !path.startsWith("/auth/refresh")) {
    const fresh = await refreshTokens();
    if (fresh) {
      res = await send(fresh.access);
    }
  }

  const data: unknown = await res.json().catch(() => ({}));
  if (!res.ok) {
    const err = data as { message?: unknown; code?: unknown };
    let msg = `ошибка ${res.status}`;
    if (typeof err.message === "string") msg = err.message;
    else if (err.message) msg = JSON.stringify(err.message);
    throw new ApiError(msg, typeof err.code === "string" ? err.code : "");
  }
  return data as T;
}

function authResponse(tokens: { access_token: string; refresh_token: string }): Tokens {
  return { access: tokens.access_token, refresh: tokens.refresh_token };
}

// Роутинг: / — витрина (на owner-поддомене — кабинет), /apply — заявка на
// подключение кофейни, /invite — активация приглашения владельца,
// /owner* — личный кабинет на поддомене (на основном домене — редирект),
// /admin — внутренняя админка создателей (вход по ADMIN_CRM_SECRET).
// SPA-fallback отдаёт index.html на любой путь (nginx try_files).
export default function App() {
  const path = window.location.pathname;

  if (path.startsWith("/admin")) return <AdminPanel />;
  if (path.startsWith("/apply")) return <OwnerApplication />;
  if (path.startsWith("/invite")) {
    // Приглашение всегда открывается на поддомене кабинета: токены сессии
    // должны оказаться в localStorage именно этого origin.
    if (ON_PUBLIC_PROD) {
      window.location.replace(OWNER_ORIGIN + path + window.location.search);
      return null;
    }
    return <OwnerInvite />;
  }

  // Публичной регистрации владельца больше нет: старая ссылка ведёт на форму заявки.
  if (path.startsWith("/owner/register")) {
    window.location.replace(publicHref("/apply"));
    return null;
  }

  // На основном домене кабинет и оферта владельцев не живут — уводим на поддомен.
  if (ON_PUBLIC_PROD && (path === "/owner" || path.startsWith("/owner/") || path === "/offer-owners")) {
    window.location.replace(OWNER_ORIGIN + path + window.location.search);
    return null;
  }

  if (path.startsWith("/owner/billing")) return <OwnerBilling />;
  if (path.startsWith("/owner/analytics")) return <OwnerAnalytics />;
  if (path.startsWith("/owner")) return <OwnerCabinet />;
  if (path === "/offer-owners") {
    return <LegalPage kind="offer-owners" fallbackTitle="Оферта для владельцев (договор)" auth />;
  }
  // На поддомене владельца корень — это кабинет, а не витрина.
  if (ON_OWNER_HOST && (path === "/" || path === "")) return <OwnerCabinet />;
  // Архива редакций нет: в оферте остаётся только дата вступления в силу и
  // перечень изменений (Приложение № 2). Старые ссылки ведут на действующую
  // редакцию, чтобы /offer/archive не показывал её под видом архива.
  if (path === "/offer/archive" || path.startsWith("/offer/archive/")) {
    window.location.replace("/offer");
    return null;
  }
  if (path.startsWith("/offer")) return <LegalPage kind="offer-guests" fallbackTitle="Публичная оферта для клиентов" />;
  if (path.startsWith("/privacy")) return <LegalPage kind="privacy" fallbackTitle="Политика обработки персональных данных" />;
  if (path.startsWith("/map")) return <MapPage />;
  return <Landing />;
}

// Публичная страница карты для WebView в приложении. Точки приходят из
// нативного кода через window.coffeelySetPoints, клик по пину уходит обратно
// в window.coffeelyBridge.onPointClick(id). Своей авторизации у страницы нет:
// список уже загружен приложением.
function MapPage() {
  // Нативный WebView может успеть отдать точки до монтирования React —
  // поэтому читаем их и из window.coffeelyPoints, а не только через callback.
  const [points, setPoints] = useState<MapPoint[]>(() => {
    const w = window as unknown as { coffeelyPoints?: MapPoint[] };
    return Array.isArray(w.coffeelyPoints) ? w.coffeelyPoints : [];
  });
  const [selected, setSelected] = useState<string | null>(null);

  useEffect(() => {
    const w = window as unknown as {
      coffeelyPoints?: MapPoint[];
      coffeelySetPoints?: (raw: MapPoint[]) => void;
    };
    w.coffeelySetPoints = (raw) => setPoints(Array.isArray(raw) ? raw : []);
    if (Array.isArray(w.coffeelyPoints)) setPoints(w.coffeelyPoints);
    return () => {
      delete w.coffeelySetPoints;
    };
  }, []);

  function onSelect(id: string) {
    setSelected(id);
    const w = window as unknown as {
      coffeelyBridge?: { onPointClick?: (id: string) => void };
    };
    w.coffeelyBridge?.onPointClick?.(id);
  }

  return (
    <PointsMap
      points={points}
      mode="view"
      selectedId={selected}
      onSelect={onSelect}
      height="100%"
      className="map-page"
    />
  );
}

/* ------------------------------- Витрина -------------------------------- */

const steps = [
  {
    n: "01",
    title: "Выберите кофейню",
    text: "В списке видно, открыта ли точка и сколько сейчас ждать: «свободно» или «примерно 5 минут».",
  },
  {
    n: "02",
    title: "Закажите",
    text: "Точка сама назначает время производства по текущей очереди и сразу показывает, к которому часу кофе будет готов.",
  },
  {
    n: "03",
    title: "Приходите к готовому",
    text: "Статус обновляется сам: принят → готовится → готов, забирайте. Назовите номер заказа на стойке и покажите приложение — этого достаточно.",
  },
];

const shopPoints = [
  {
    title: "Дедлайн вместо очереди",
    text: "Бариста видит не «список заказов», а «№K7M2 — к 8:41, делать сейчас». Напиток начинают вовремя, а не когда дойдут руки.",
  },
  {
    title: "Ёмкость точки, а не мечты",
    text: "В пик приложение не отклоняет заказ из-за «перегрузки»: оно сдвигает время готовности по текущей очереди, и гость видит реальный срок.",
  },
  {
    title: "Базовая аналитика",
    text: "Заказы, выручка, средний чек, доля выданных в дедлайн, отмены и нагрузка по часам — в кабинете владельца, по точке и по дню.",
  },
];

function Landing() {
  return (
    <>
      <header className="top">
        <div className="top__inner">
          <a className="logo" href="/" aria-label="coffeely">
            <span className="logo__mark" aria-hidden="true" />
            coffeely
          </a>
          <nav className="top__nav">
            <a href="/#how">Как это работает</a>
            <a href="/#shops">Для кофеен</a>
            <a href="/apply">Оставить заявку</a>
            <a href={ownerHref("/owner")}>Вход для владельцев</a>
            <a className="top__cta" href="/#download">
              Скачать
            </a>
          </nav>
        </div>
      </header>

      <main id="top">
        <section className="hero">
          <div className="hero__inner">
            <div className="hero__text">
              <p className="eyebrow">Предзаказ кофе</p>
              <h1>
                Кофе готов к тому моменту, когда вы подошли
              </h1>
              <p className="lede">
                Выберите кофейню рядом, закажите и идите. Приложение покажет
                примерное ожидание до заказа и точное время готовности после —
                и обновит статус, пока вы в пути.
              </p>
              <div className="hero__actions">
                <a className="button" href={APK_URL}>
                  Скачать приложение
                  <span className="button__hint">APK · Android 8.0+</span>
                </a>
                <a className="button button--ghost" href="/apply">
                  Оставить заявку для кофейни
                </a>
              </div>
              <p className="fineprint">
                Оплата в кофейне при получении: заказ оформляете здесь,
                платите на стойке.
              </p>
            </div>

            <div className="phone" aria-hidden="true">
              <div className="phone__screen">
                <div className="phone__bar">
                  <span>Заказ №K7M2</span>
                  <span className="phone__muted">мои заказы</span>
                </div>
                <p className="phone__label">Готовим ваш кофе</p>
                <p className="phone__time">Будет готов к&nbsp;8:41</p>
                <div className="phone__progress">
                  <span />
                </div>
                <div className="phone__status">готовится</div>
                <div className="phone__card">
                  <div className="phone__row">
                    <span>Капучино ×1</span>
                    <span>250 ₽</span>
                  </div>
                  <div className="phone__row phone__muted">
                    <span>Итого</span>
                    <span>250 ₽ · оплата в кофейне</span>
                  </div>
                </div>
                <div className="phone__card phone__card--ghost">
                  <div className="phone__row">
                    <span>№M3T9 · Американо</span>
                    <span>выдан</span>
                  </div>
                </div>
                <div className="phone__timeline">
                  <span className="dot dot--done" />
                  <span className="line line--done" />
                  <span className="dot dot--active" />
                  <span className="line" />
                  <span className="dot" />
                </div>
                <p className="phone__foot">
                  coffeely на Ленина · ул. Ленина 1
                </p>
              </div>
            </div>
          </div>
        </section>

        <section id="how" className="section">
          <h2>Как это работает</h2>
          <div className="grid grid--3">
            {steps.map((s) => (
              <article className="card" key={s.n}>
                <span className="card__n">{s.n}</span>
                <h3>{s.title}</h3>
                <p>{s.text}</p>
              </article>
            ))}
          </div>
        </section>

        <section id="shops" className="section section--dark">
          <div className="section__head">
            <h2>Для кофеен</h2>
            <p className="section__lede">
              Не «ещё один агрегатор с комиссией», а расписание производства
              точки. Вы платите фиксированно за точку и оставляете себе чек
              целиком.
            </p>
          </div>
          <div className="grid grid--3">
            {shopPoints.map((s) => (
              <article className="card card--dark" key={s.title}>
                <h3>{s.title}</h3>
                <p>{s.text}</p>
              </article>
            ))}
          </div>
          <div className="pitch">
            <div>
              <p className="pitch__price">Личный кабинет для владельцев</p>
              <p className="pitch__note">
                Подключение — по заявке: оставьте данные кофейни, мы проверим
                их, позвоним, заключим договор и откроем личный кабинет.
              </p>
            </div>
            <a className="button button--light" href="/apply">
              Оставить заявку
            </a>
          </div>
        </section>

        <section id="download" className="section">
          <div className="download">
            <div>
              <p className="eyebrow">Приложение для гостей</p>
              <h2>Скачать coffeely</h2>
              <p className="lede">
                Android 8.0 и новее. Пока приложение не в Google Play —
                ставится из файла. iOS в разработке.
              </p>
            </div>
            <ol className="install">
              <li>Скачайте APK по кнопке ниже.</li>
              <li>
                В ответ на предупреждение разрешите установку из браузера
                («Разрешить из этого источника»).
              </li>
              <li>Откройте файл и нажмите «Установить».</li>
            </ol>
            <a className="button button--wide" href={APK_URL}>
              Скачать APK
              <span className="button__hint">последняя сборка</span>
            </a>
          </div>
        </section>
      </main>

      <footer className="foot">
        <div className="foot__inner">
          <span className="logo logo--small">
            <span className="logo__mark" aria-hidden="true" />
            coffeely
          </span>
          <LegalLinks />
          <span className="foot__muted">
            © {new Date().getFullYear()} Inceptech ·{" "}
            <a href={`mailto:${CONTACT}`}>{CONTACT}</a>
          </span>
        </div>
      </footer>
    </>
  );
}

/* ------------------- Юридические документы (публичные) ------------------ */

type LegalDoc = {
  kind: string;
  title: string;
  version: string;
  published_at: string;
  content_md: string;
};

function LegalPage({
  kind,
  fallbackTitle,
  auth = false,
}: {
  kind: string;
  fallbackTitle: string;
  auth?: boolean;
}) {
  const [doc, setDoc] = useState<LegalDoc | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    // Оферта для владельцев доступна только владельцу после входа в кабинет.
    const token = auth ? loadTokens()?.access : null;
    void api<LegalDoc>(`/legal/documents/${kind}`, token ? { token } : {})
      .then(setDoc)
      .catch((err) => setError(err instanceof Error ? err.message : "не удалось загрузить документ"));
  }, [kind, auth]);

  return (
    <OwnerShell
      title={doc?.title ?? fallbackTitle}
      subtitle={doc ? `Редакция ${doc.version} от ${doc.published_at}` : "Загружаем документ…"}
    >
      {error && <p className="owner__error">{error}</p>}
      {doc && (
        <article className="legal">
          <MarkdownView md={doc.content_md} />
        </article>
      )}
      <p className="owner__hint">
        Другие документы: <a href={publicHref("/offer")}>оферта для клиентов</a> ·{" "}
        <a href="/privacy">политика обработки данных</a>
      </p>
    </OwnerShell>
  );
}

function LegalLinks() {
  return (
    <span className="foot__muted foot__legal">
      <a href={publicHref("/offer")}>Оферта для клиентов</a> ·{" "}
      <a href="/privacy">Политика ПД</a>
    </span>
  );
}

// Небольшой Markdown-рендерер без внешних зависимостей: документы используют
// заголовки, списки, таблицы, жирный шрифт и ссылки — этого достаточно.
function MarkdownView({ md }: { md: string }) {
  const lines = md.split(/\r?\n/);
  const blocks: ReactNode[] = [];
  let i = 0;
  let key = 0;

  const isBlockStart = (s: string) =>
    /^(#{1,6}\s|\-\s|\|\s*|---+\s*$)/.test(s.trim());

  while (i < lines.length) {
    const raw = lines[i];
    const line = raw.trim();
    if (!line) {
      i++;
      continue;
    }

    if (/^---+$/.test(line)) {
      blocks.push(<hr key={key++} />);
      i++;
      continue;
    }

    const heading = raw.match(/^(#{1,6})\s+(.*)$/);
    if (heading) {
      const content = inlineFormat(heading[2]);
      const level = heading[1].length;
      if (level === 1) blocks.push(<h1 key={key++}>{content}</h1>);
      else if (level === 2) blocks.push(<h2 key={key++}>{content}</h2>);
      else if (level === 3) blocks.push(<h3 key={key++}>{content}</h3>);
      else if (level === 4) blocks.push(<h4 key={key++}>{content}</h4>);
      else blocks.push(<h5 key={key++}>{content}</h5>);
      i++;
      continue;
    }

    if (line.startsWith("- ")) {
      const items: string[] = [];
      while (i < lines.length && lines[i].trim().startsWith("- ")) {
        items.push(lines[i].trim().slice(2));
        i++;
      }
      blocks.push(
        <ul key={key++}>
          {items.map((item, n) => (
            <li key={n}>{inlineFormat(item)}</li>
          ))}
        </ul>,
      );
      continue;
    }

    if (line.startsWith("|")) {
      const rows: string[][] = [];
      while (i < lines.length && lines[i].trim().startsWith("|")) {
        const cells = lines[i]
          .trim()
          .replace(/^\|/, "")
          .replace(/\|$/, "")
          .split("|")
          .map((c) => c.trim());
        // Разделитель шапки таблицы: |---|---|
        if (!cells.every((c) => /^:?-{2,}:?$/.test(c))) rows.push(cells);
        i++;
      }
      if (rows.length > 0) {
        const [head, ...body] = rows;
        blocks.push(
          <div className="legal__table" key={key++}>
            <table>
              <thead>
                <tr>
                  {head.map((cell, n) => (
                    <th key={n}>{inlineFormat(cell)}</th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {body.map((row, r) => (
                  <tr key={r}>
                    {row.map((cell, c) => (
                      <td key={c}>{inlineFormat(cell)}</td>
                    ))}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>,
        );
      }
      continue;
    }

    // Абзац до пустой строки или следующего блока.
    const paragraph: string[] = [];
    while (i < lines.length && lines[i].trim() && !isBlockStart(lines[i]) && !lines[i].trim().startsWith("|")) {
      paragraph.push(lines[i].trim());
      i++;
    }
    if (paragraph.length === 0) {
      // Страховка от зацикливания на нераспознанной строке.
      paragraph.push(line);
      i++;
    }
    blocks.push(<p key={key++}>{inlineFormat(paragraph.join(" "))}</p>);
  }

  return <div className="legal__text">{blocks}</div>;
}

function inlineFormat(text: string): ReactNode[] {
  const parts = text.split(/(\*\*[^*]+\*\*|\[[^\]]+\]\([^)]+\))/g);
  return parts.map((part, index) => {
    if (part.startsWith("**") && part.endsWith("**") && part.length > 4) {
      return <strong key={index}>{part.slice(2, -2)}</strong>;
    }
    const link = part.match(/^\[([^\]]+)]\(([^)]+)\)$/);
    if (link) {
      const external = /^https?:\/\//.test(link[2]);
      return (
        <a key={index} href={link[2]} target={external ? "_blank" : undefined} rel="noreferrer">
          {link[1]}
        </a>
      );
    }
    return part;
  });
}

/* --------------------- Заявка на подключение кофейни -------------------- */

// Публичная форма «Оставить заявку»: аккаунт не создаётся, пароля нет.
// Мы проверяем данные, звоним, заключаем договор и только потом отправляем
// приглашение в кабинет.
function OwnerApplication() {
  const [form, setForm] = useState({
    brandName: "",
    city: "",
    address: "",
    contactName: "",
    phone: "",
    email: "",
    legalStatus: "ip",
    inn: "",
  });
  const [consent, setConsent] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState(false);

  function set(key: keyof typeof form, value: string) {
    setForm((f) => ({ ...f, [key]: value }));
  }

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (!consent) {
      setError("Нужно согласие на обработку персональных данных.");
      return;
    }
    setBusy(true);
    setError(null);
    try {
      await api("/owner-applications", {
        body: {
          brand_name: form.brandName.trim(),
          city: form.city.trim(),
          address: form.address.trim(),
          contact_name: form.contactName.trim(),
          phone: form.phone.trim(),
          email: form.email.trim(),
          legal_status: form.legalStatus,
          inn: form.inn.trim(),
          consent,
        },
      });
      setDone(true);
    } catch (err) {
      setError(err instanceof Error ? err.message : "ошибка сети");
    } finally {
      setBusy(false);
    }
  }

  if (done) {
    return (
      <OwnerShell
        title="Заявка отправлена"
        subtitle="Спасибо! Мы проверим данные кофейни, позвоним на указанный телефон и расскажем, как заключить договор."
      >
        <section className="owner__block">
          <p className="owner__hint">
            Если нужно что-то уточнить или добавить — напишите на{" "}
            <a href={`mailto:${CONTACT}`}>{CONTACT}</a>.
          </p>
          <a className="button button--ghost" href={publicHref("/")}>
            ← На главную
          </a>
        </section>
      </OwnerShell>
    );
  }

  return (
    <OwnerShell
      title="Подключение кофейни"
      subtitle="Оставьте заявку — проверим данные, позвоним на официальный номер кофейни и откроем кабинет после заключения договора."
    >
      <form className="owner__form" onSubmit={submit}>
        <div className="owner__grid">
          <label className="field">
            <span>Название кофейни</span>
            <input
              required
              value={form.brandName}
              onChange={(e) => set("brandName", e.target.value)}
              placeholder="Кофейня у дома"
            />
          </label>
          <label className="field">
            <span>Город</span>
            <input
              required
              value={form.city}
              onChange={(e) => set("city", e.target.value)}
              placeholder="Москва"
            />
          </label>
          <label className="field" style={{ gridColumn: "1 / -1" }}>
            <span>Адрес кофейни</span>
            <input
              required
              value={form.address}
              onChange={(e) => set("address", e.target.value)}
              placeholder="ул. Ленина, 1"
            />
          </label>
          <label className="field">
            <span>ФИО контактного лица</span>
            <input
              required
              value={form.contactName}
              onChange={(e) => set("contactName", e.target.value)}
              placeholder="Иванов Иван Иванович"
            />
          </label>
          <label className="field">
            <span>Телефон</span>
            <input
              required
              type="tel"
              value={form.phone}
              onChange={(e) => set("phone", e.target.value)}
              placeholder="+7 999 123-45-67"
            />
          </label>
          <label className="field">
            <span>Email</span>
            <input
              required
              type="email"
              value={form.email}
              onChange={(e) => set("email", e.target.value)}
              placeholder="owner@кофейня.ру"
            />
          </label>
          <label className="field">
            <span>Статус</span>
            <select
              required
              value={form.legalStatus}
              onChange={(e) => set("legalStatus", e.target.value)}
            >
              <option value="ip">ИП</option>
              <option value="ooo">ООО</option>
              <option value="self_employed">Самозанятый</option>
            </select>
          </label>
          <label className="field">
            <span>ИНН</span>
            <input
              required
              inputMode="numeric"
              pattern="[0-9]{10,12}"
              title="10 цифр для ООО, 12 цифр для ИП или самозанятого"
              value={form.inn}
              onChange={(e) => set("inn", e.target.value)}
              placeholder="123456789012"
            />
          </label>
        </div>
        {error && <p className="owner__error">{error}</p>}
        <label className="field field--check">
          <input
            type="checkbox"
            checked={consent}
            onChange={(e) => setConsent(e.target.checked)}
            required
          />
          <span>
            Даю согласие на обработку персональных данных в соответствии с{" "}
            <a href="/privacy" target="_blank" rel="noreferrer">
              политикой обработки персональных данных
            </a>
          </span>
        </label>
        <button className="button button--wide" disabled={busy || !consent}>
          {busy ? "Отправляем…" : "Отправить заявку"}
        </button>
      </form>
      <p className="owner__hint">
        Уже подключены?{" "}
        <a href={ownerHref("/owner")} className="owner__link">
          Войти в кабинет
        </a>
      </p>
    </OwnerShell>
  );
}

/* --------------------- Активация приглашения владельца ------------------- */

// Одноразовая ссылка из письма: владелец сам задаёт пароль и попадает в кабинет.
function OwnerInvite() {
  const token = new URLSearchParams(window.location.search).get("token")?.trim() ?? "";
  const [loading, setLoading] = useState(true);
  const [email, setEmail] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [password, setPassword] = useState("");
  const [repeat, setRepeat] = useState("");
  const [busy, setBusy] = useState(false);
  const [submitError, setSubmitError] = useState<string | null>(null);

  useEffect(() => {
    if (!token) {
      setError("В ссылке нет токена приглашения. Запросите новое приглашение у администратора.");
      setLoading(false);
      return;
    }
    void api<{ email: string; expires_at: string }>(`/owners/invite/${encodeURIComponent(token)}`)
      .then((info) => {
        setEmail(info.email);
        setLoading(false);
      })
      .catch((err) => {
        setError(err instanceof Error ? err.message : "приглашение недействительно");
        setLoading(false);
      });
  }, [token]);

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (password.length < 8) {
      setSubmitError("Пароль — минимум 8 символов.");
      return;
    }
    if (password !== repeat) {
      setSubmitError("Пароли не совпадают.");
      return;
    }
    setBusy(true);
    setSubmitError(null);
    try {
      const data = await api<{ tokens: { access_token: string; refresh_token: string } }>(
        "/owners/invite/accept",
        { body: { token, password } },
      );
      saveTokens(authResponse(data.tokens));
      window.location.href = "/owner";
    } catch (err) {
      setSubmitError(err instanceof Error ? err.message : "не удалось сохранить пароль");
      setBusy(false);
    }
  }

  return (
    <OwnerShell
      title="Активация кабинета"
      subtitle="Задайте пароль для входа в кабинет владельца кофейни."
    >
      {loading && <p className="owner__hint">Проверяем приглашение…</p>}
      {error && (
        <section className="owner__block">
          <p className="owner__error">{error}</p>
          <p className="owner__hint">
            Нужна помощь? Напишите на <a href={`mailto:${CONTACT}`}>{CONTACT}</a>.
          </p>
        </section>
      )}
      {!loading && !error && (
        <form className="owner__form" onSubmit={submit}>
          {email && (
            <p className="owner__hint">
              Кабинет для <strong>{email}</strong>
            </p>
          )}
          <label className="field">
            <span>Пароль (минимум 8 символов)</span>
            <input
              type="password"
              required
              minLength={8}
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              autoComplete="new-password"
            />
          </label>
          <label className="field">
            <span>Повторите пароль</span>
            <input
              type="password"
              required
              minLength={8}
              value={repeat}
              onChange={(e) => setRepeat(e.target.value)}
              autoComplete="new-password"
            />
          </label>
          {submitError && <p className="owner__error">{submitError}</p>}
          <button className="button button--wide" disabled={busy}>
            {busy ? "Сохраняем…" : "Сохранить пароль и войти"}
          </button>
        </form>
      )}
    </OwnerShell>
  );
}

/* ------------------------- Личный кабинет -------------------------------- */

type Break = { start: string; end: string };

type Point = {
  id: string;
  title: string;
  address: string;
  lat?: number;
  lng?: number;
  capacity_config: {
    window_minutes?: number;
    max_orders_per_window?: number;
    work_start: string;
    work_end: string;
    breaks?: Break[];
    accept_eta_minutes?: number;
  };
  is_active: boolean;
  verification_status?: "pending" | "approved" | "rejected";
  verification_note?: string;
  verification_requested_at?: string;
  // Биллинг: точка работает, только когда verified и paid (или идёт триал).
  payment_code?: string;
  billing_status?: "free" | "active" | "trial" | "suspended";
  paid_until?: string;
  trial_ends_at?: string;
  trial_used?: boolean;
  days_left?: number;
};

type Barista = {
  id: string;
  email: string;
  created_at: string;
  // Пароль сервер не хранит и не возвращает (только argon2id-хеш). Забытый
  // пароль владелец заменяет новым через «Изменить».
  // Оставлены для старых аккаунтов: новых бариста создаём без фиксированной
  // точки, точки задаются графиком смен.
  point_id?: string;
  point_title?: string;
};

// Смена графика: какой день, точка и локальные часы. Бариста может работать
// на разных точках в разные дни — точки задаются только сменами.
type Shift = {
  id: string;
  barista_id?: string;
  point_id: string;
  point_title: string;
  work_date: string;
  starts_at: string;
  ends_at: string;
};

type MenuItem = {
  id: string;
  title: string;
  price_minor: number;
  prep_seconds: number;
  is_available: boolean;
  addons: Addon[];
};

type Addon = {
  id: string;
  menu_item_id: string;
  title: string;
  price_minor: number;
  prep_seconds: number;
  is_available: boolean;
};

const TARIFFS = [
  {
    name: "Единый тариф",
    price: "1 500 ₽/мес",
    note: "за одну точку",
  },
];

type LegalPendingDoc = {
  kind: string;
  title: string;
  version: string;
  published_at: string;
};

function legalHref(kind: string): string {
  if (kind === "offer-owners") return "/offer-owners";
  if (kind === "privacy") return "/privacy";
  return "/offer";
}

// Подпись отдельной галочки для каждого документа: согласие на обработку ПД
// и принятие оферты — самостоятельные отметки, а не одна общая.
function legalConsentText(kind: string): string {
  if (kind === "privacy") {
    return "Даю согласие на обработку персональных данных в соответствии с Политикой обработки персональных данных";
  }
  if (kind === "offer-owners") return "Принимаю оферту для владельцев (договор)";
  if (kind === "offer-guests") return "Принимаю публичную оферту для клиентов";
  return "Принимаю документ";
}

/* --------------------------- Биллинг владельца --------------------------- */

type BillingPoint = {
  id: string;
  title: string;
  payment_code: string;
  verification_status: "pending" | "approved" | "rejected";
  paid_until?: string;
  trial_ends_at?: string;
  trial_used: boolean;
  status: "free" | "active" | "trial" | "suspended";
  days_left: number;
  amount_minor: number;
};

type BillingPayment = {
  id: string;
  point_id: string;
  point_title: string;
  amount_minor: number;
  period_start: string;
  period_end: string;
  status: "claimed" | "confirmed" | "rejected";
  code: string;
  comment: string;
  receipt_no?: string;
  review_note?: string;
  claimed_at: string;
  reviewed_at?: string;
};

type BillingOverview = {
  card: string;
  card_holder: string;
  contact: string;
  price_minor: number;
  points: BillingPoint[];
  payments: BillingPayment[];
};

// Даты биллинга приходят как YYYY-MM-DD; владельцу показываем привычное
// ДД.ММ.ГГГГ. Период — месяц, который оплачивает платёж.
function fmtDate(value?: string): string {
  if (!value) return "";
  const [y, m, d] = value.slice(0, 10).split("-");
  if (!y || !m || !d) return value;
  return `${d}.${m}.${y}`;
}

function fmtPeriod(start: string, end: string): string {
  return `${fmtDate(start)} — ${fmtDate(end)}`;
}

const PAYMENT_LABEL: Record<BillingPayment["status"], string> = {
  claimed: "на проверке",
  confirmed: "оплачено",
  rejected: "отклонено",
};

const PAYMENT_TONE: Record<BillingPayment["status"], string> = {
  claimed: "badge badge--pending",
  confirmed: "badge badge--approved",
  rejected: "badge badge--rejected",
};

function billingLabel(p: BillingPoint): string {
  switch (p.status) {
    case "free":
      return "бесплатная точка";
    case "active":
      return p.paid_until ? `оплачена до ${fmtDate(p.paid_until)}` : "оплачена";
    case "trial":
      return p.trial_ends_at
        ? `первый месяц бесплатно до ${fmtDate(p.trial_ends_at)}`
        : "первый месяц бесплатно";
    default:
      if (p.verification_status !== "approved") return "ожидает проверки адреса";
      return p.trial_used ? "не оплачена — гости точку не видят" : "первый месяц бесплатно";
  }
}

function billingTone(p: BillingPoint): string {
  if (p.status === "active") return "badge badge--approved";
  if (p.status === "trial" || p.status === "free") return "badge";
  if (p.verification_status !== "approved") return "badge badge--pending";
  if (!p.trial_used) return "badge";
  return "badge badge--rejected";
}

// BillingDetails — общие реквизиты и правила, одни на все точки.
function BillingDetails({ data }: { data: BillingOverview }) {
  return (
    <>
      <p className="owner__hint">
        Первый месяц по каждой точке — бесплатно, дальше —{" "}
        {minorToRub(data.price_minor)} ₽/мес. Оплата вручную: переведите на карту
        и укажите код точки в комментарии. Чек придёт через «Мой налог».
      </p>
      {data.card ? (
        <p className="owner__hint">
          Карта: <strong>{data.card}</strong>
          {data.card_holder ? ` · ${data.card_holder}` : ""}
          {" · "}вопросы — <a href={`mailto:${data.contact}`}>{data.contact}</a>
        </p>
      ) : (
        <p className="owner__hint">
          Реквизиты пока не заданы — напишите на{" "}
          <a href={`mailto:${data.contact}`}>{data.contact}</a>, пришлём счёт.
        </p>
      )}
    </>
  );
}

// BillingCode — код точки, который владелец пишет в комментарии к переводу.
function BillingCode({ code, onCopied }: { code: string; onCopied: (msg: string) => void }) {
  async function copy() {
    try {
      await navigator.clipboard.writeText(code);
      onCopied(`Код ${code} скопирован.`);
    } catch {
      window.prompt("Скопируйте код платежа:", code);
    }
  }
  return (
    <div className="billing__code">
      <span className="billing__code-value">{code}</span>
      <button type="button" className="button button--ghost" onClick={() => void copy()}>
        Копировать код
      </button>
    </div>
  );
}

// BillingHistory — платежи: период, сумма и статус без внутренних заметок.
// Причину показываем только у отклонённых, чек — у подтверждённых.
function BillingHistory({
  payments,
  showPoint,
}: {
  payments: BillingPayment[];
  showPoint?: boolean;
}) {
  if (payments.length === 0) {
    return <p className="owner__hint">Платежей пока нет.</p>;
  }
  return (
    <div className="billing__history">
      {payments.map((pm) => (
        <div className="billing__pay" key={pm.id}>
          <div className="billing__pay-main">
            <strong>{fmtPeriod(pm.period_start, pm.period_end)}</strong>
            {showPoint ? <span className="billing__pay-sub"> · {pm.point_title}</span> : null}
          </div>
          <div className="billing__pay-side">
            <span>{minorToRub(pm.amount_minor)} ₽</span>
            <span className={PAYMENT_TONE[pm.status]}>{PAYMENT_LABEL[pm.status]}</span>
          </div>
          {pm.status === "rejected" && pm.review_note ? (
            <p className="owner__hint owner__hint--tight">Причина: {pm.review_note}</p>
          ) : null}
          {pm.status === "confirmed" && pm.receipt_no ? (
            <p className="owner__hint owner__hint--tight">Чек: {pm.receipt_no}</p>
          ) : null}
        </div>
      ))}
    </div>
  );
}

// OwnerBilling — отдельная страница оплаты. У точки в кабинете одна кнопка,
// которая ведёт сюда: здесь реквизиты, код и ровно одно действие по точке.
function OwnerBilling() {
  const [state, setState] = useState<"loading" | "login" | "ready">("loading");
  const [data, setData] = useState<BillingOverview | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [authNotice, setAuthNotice] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  const pointID = new URLSearchParams(window.location.search).get("point");

  async function load() {
    try {
      const t = loadTokens();
      const overview = await api<BillingOverview>("/admin/billing", { token: t?.access });
      setData(overview);
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : "не удалось загрузить оплату");
    }
  }

  useEffect(() => {
    const onExpired = (event: Event) => {
      const detail = (event as CustomEvent<{ message?: string }>).detail;
      setAuthNotice(detail?.message ?? "Сессия истекла — войдите снова.");
      setState("login");
    };
    window.addEventListener("coffeely:session-expired", onExpired);
    return () => window.removeEventListener("coffeely:session-expired", onExpired);
  }, []);

  useEffect(() => {
    void (async () => {
      const t = loadTokens();
      if (!t) {
        setState("login");
        return;
      }
      try {
        const me = await api<User>("/auth/me", { token: t.access });
        if (me.role !== "owner") throw new Error("не владелец");
        await load();
        setState("ready");
      } catch {
        clearTokens();
        setState("login");
      }
    })();
  }, []);

  async function startTrial(point: BillingPoint) {
    if (!window.confirm(
      `Включить первый месяц бесплатно для точки «${point.title}»? Он даётся один раз на точку.`,
    )) {
      return;
    }
    setBusy(point.id);
    setError(null);
    try {
      await api(`/admin/points/${point.id}/trial`, { method: "POST", token: loadTokens()?.access });
      await load();
      setNotice(`Первый месяц по точке «${point.title}» включён.`);
    } catch (err) {
      setError(err instanceof Error ? err.message : "не удалось включить пробный месяц");
    } finally {
      setBusy(null);
    }
  }

  async function claimPayment(point: BillingPoint) {
    if (!window.confirm(
      `Переведите ${minorToRub(point.amount_minor)} ₽ на карту и укажите в комментарии код ${point.payment_code}. ` +
      "Затем нажмите «ОК»: платёж подтвердят вручную, точка включится после этого.",
    )) {
      return;
    }
    // Второе подтверждение: заявка уходит в ручную сверку, поэтому владелец
    // явно подтверждает достоверность данных и принятие оферты для кофеен.
    if (!window.confirm(
      "Вы подтверждаете, что указали реальные данные перевода, и принимаете " +
      "оферту для владельцев (договор)?",
    )) {
      return;
    }
    setBusy(point.id);
    setError(null);
    try {
      await api(`/admin/points/${point.id}/claim-payment`, {
        method: "POST",
        body: { comment: point.payment_code },
        token: loadTokens()?.access,
      });
      await load();
      setNotice("Заявка отправлена — точка включится после подтверждения платежа.");
    } catch (err) {
      setError(err instanceof Error ? err.message : "не удалось отправить заявку");
    } finally {
      setBusy(null);
    }
  }

  if (state === "loading") {
    return (
      <OwnerShell title="Оплата" subtitle="Загружаем…">
        <p className="owner__hint">…</p>
      </OwnerShell>
    );
  }
  if (state === "login") {
    return (
      <OwnerLogin
        notice={authNotice}
        onDone={async () => {
          await load();
          setState("ready");
        }}
      />
    );
  }

  const point = data?.points.find((p) => p.id === pointID) ?? null;
  const payments = data
    ? point
      ? data.payments.filter((pm) => pm.point_id === point.id)
      : data.payments
    : [];

  return (
    <OwnerShell
      title="Оплата"
      subtitle={point ? point.title : "Код точки, сумма и история платежей"}
      onLogout={() => {
        const t = loadTokens();
        if (t) void api("/auth/logout", { body: { refresh_token: t.refresh } });
        clearTokens();
        window.location.href = "/";
      }}
    >
      <section className="owner__block">
        <a className="button button--ghost" href="/owner">
          ← В кабинет
        </a>
      </section>

      {error && <p className="owner__error">{error}</p>}
      {notice && <p className="owner__hint">{notice}</p>}

      {!data ? (
        <p className="owner__hint">Загружаем…</p>
      ) : (
        <>
          <section className="owner__block">
            <BillingDetails data={data} />
          </section>

          {point ? (
            <section className="owner__block">
              <h3>{point.title}</h3>
              <p className="owner__hint owner__hint--tight">
                <span className={billingTone(point)}>{billingLabel(point)}</span>
              </p>
              <BillingCode code={point.payment_code} onCopied={setNotice} />
              <p className="owner__hint">
                Сумма: {minorToRub(point.amount_minor)} ₽/мес. В комментарии к переводу
                укажите код точки — этого достаточно, чтобы найти платёж.
              </p>
              <div className="owner__row">
                {point.verification_status !== "approved" ? (
                  <span className="badge badge--pending">Оплата откроется после проверки адреса</span>
                ) : point.status === "active" ? (
                  <button
                    type="button"
                    className="button"
                    disabled={busy === point.id}
                    onClick={() => void claimPayment(point)}
                  >
                    {busy === point.id ? "Отправляем…" : "Продлить на месяц"}
                  </button>
                ) : !point.trial_used ? (
                  <button
                    type="button"
                    className="button"
                    disabled={busy === point.id}
                    onClick={() => void startTrial(point)}
                  >
                    {busy === point.id ? "Включаем…" : "Взять первый месяц бесплатно"}
                  </button>
                ) : (
                  <button
                    type="button"
                    className="button"
                    disabled={busy === point.id}
                    onClick={() => void claimPayment(point)}
                  >
                    {busy === point.id ? "Отправляем…" : "Я оплатил"}
                  </button>
                )}
              </div>
            </section>
          ) : (
            <section className="owner__block">
              <h3>Точки</h3>
              {data.points.length === 0 ? (
                <p className="owner__hint">Точек пока нет.</p>
              ) : (
                <div className="list">
                  {data.points.map((p) => (
                    <div className="list__row" key={p.id}>
                      <div className="billing__pay-main">
                        <strong>{p.title}</strong>{" "}
                        <span className={billingTone(p)}>{billingLabel(p)}</span>
                        <div className="billing__pay-sub">код {p.payment_code}</div>
                      </div>
                      <a className="button button--ghost" href={`/owner/billing?point=${p.id}`}>
                        Оплатить
                      </a>
                    </div>
                  ))}
                </div>
              )}
            </section>
          )}

          <section className="owner__block">
            <h3>История платежей</h3>
            <BillingHistory payments={payments} showPoint={!point} />
          </section>
        </>
      )}
    </OwnerShell>
  );
}

function OwnerCabinet() {
  const [state, setState] = useState<"loading" | "login" | "ready">("loading");
  const [points, setPoints] = useState<Point[]>([]);
  const [baristas, setBaristas] = useState<Barista[]>([]);
  const [brand, setBrand] = useState("");
  const [cancelEnabled, setCancelEnabled] = useState(false);
  const [profileOk, setProfileOk] = useState(true);
  const [notice, setNotice] = useState<string | null>(null);
  const [authNotice, setAuthNotice] = useState<string | null>(null);
  const [legalPending, setLegalPending] = useState<LegalPendingDoc[]>([]);
  const [legalBusy, setLegalBusy] = useState(false);
  const [legalChecked, setLegalChecked] = useState<Record<string, boolean>>({});
  const [legalLoaded, setLegalLoaded] = useState(false);
  const [legalLoadError, setLegalLoadError] = useState<string | null>(null);
  const [legalError, setLegalError] = useState<string | null>(null);

  async function refreshData(token: string) {
    const [p, b, profile] = await Promise.all([
      api<{ points: Point[] }>("/admin/points", { token }),
      api<{ baristas: Barista[] }>("/admin/baristas", { token }),
      // Название кофейни — необязательная часть кабинета: если бэкенд старее
      // фронтенда и /admin/profile ещё нет, владелец не должен вылетать из входа.
      api<{ brand_name: string; cancel_enabled?: boolean }>("/admin/profile", { token }).catch(() => null),
    ]);
    setPoints(p.points);
    setBaristas(b.baristas);
    setProfileOk(profile !== null);
    if (profile) {
      setBrand(profile.brand_name);
      setCancelEnabled(Boolean(profile.cancel_enabled));
    }
  }

  async function loadLegal(token: string) {
    try {
      const status = await api<{ pending: LegalPendingDoc[] }>("/legal/acceptance", { token });
      setLegalPending(status.pending ?? []);
      setLegalChecked({});
      setLegalLoaded(true);
      setLegalLoadError(null);
    } catch (err) {
      // Ошибка проверки документов не пропускает в кабинет: показываем экран
      // с кнопкой «Повторить», иначе блокировку можно было бы обойти сетевым сбоем.
      setLegalLoadError(err instanceof Error ? err.message : "не удалось проверить документы");
    }
  }

  async function acceptLegal() {
    const t = loadTokens();
    if (!t || legalPending.length === 0) return;
    setLegalBusy(true);
    setLegalError(null);
    try {
      const status = await api<{ pending: LegalPendingDoc[] }>("/legal/acceptance", {
        method: "POST",
        body: { documents: legalPending.map((d) => ({ kind: d.kind, version: d.version })) },
        token: t.access,
      });
      setLegalPending(status.pending ?? []);
      setLegalChecked({});
    } catch (err) {
      setLegalError(err instanceof Error ? err.message : "не удалось сохранить согласие");
    } finally {
      setLegalBusy(false);
    }
  }

  const allLegalChecked =
    legalPending.length > 0 && legalPending.every((d) => Boolean(legalChecked[d.kind]));

  // ApiClient сайта сам обновляет access по refresh; если сессия просрочена,
  // он шлёт событие — возвращаем владельца на вход с объяснением.
  useEffect(() => {
    const onExpired = (event: Event) => {
      const detail = (event as CustomEvent<{ message?: string }>).detail;
      setAuthNotice(detail?.message ?? "Сессия истекла — войдите снова.");
      setLegalPending([]);
      setLegalChecked({});
      setLegalLoaded(false);
      setLegalLoadError(null);
      setState("login");
    };
    window.addEventListener("coffeely:session-expired", onExpired);
    return () => window.removeEventListener("coffeely:session-expired", onExpired);
  }, []);

  useEffect(() => {
    void (async () => {
      const t = loadTokens();
      if (!t) {
        setState("login");
        return;
      }
      try {
        const me = await api<User>("/auth/me", { token: t.access });
        if (me.role !== "owner") throw new Error("не владелец");
        const fresh = loadTokens() ?? t;
        await refreshData(fresh.access);
        await loadLegal(fresh.access);
        setState("ready");
      } catch {
        clearTokens();
        setState("login");
      }
    })();
  }, []);

  if (state === "loading") {
    return <OwnerShell title="Личный кабинет" subtitle="Загружаем…"><p className="owner__hint">…</p></OwnerShell>;
  }
  if (state === "login") {
    return <OwnerLogin notice={authNotice} onDone={async () => {
      const t = loadTokens();
      if (t) {
        await refreshData(t.access);
        await loadLegal(t.access);
      }
      setAuthNotice(null);
      setState("ready");
    }} />;
  }

  // Не удалось проверить акцепт — не пускаем дальше, даём повторить запрос.
  if (!legalLoaded) {
    return (
      <OwnerShell
        title="Проверяем документы"
        subtitle="Без подтверждения актуальных редакций работа в кабинете недоступна."
        onLogout={() => {
          clearTokens();
          window.location.href = "/";
        }}
      >
        <section className="owner__block owner__legal-gate">
          {legalLoadError && <p className="owner__error">{legalLoadError}</p>}
          <button
            className="button"
            onClick={() => {
              const t = loadTokens();
              if (t) void loadLegal(t.access);
            }}
          >
            Повторить
          </button>
        </section>
      </OwnerShell>
    );
  }

  // Новая редакция документа блокирует кабинет до явного акцепта — тем же
  // механизмом, что и в приложении у гостя. Галочка отдельная для каждого
  // документа: согласие на обработку ПД не смешано с принятием оферты.
  if (legalPending.length > 0) {
    return (
      <OwnerShell
        title="Обновились документы"
        subtitle="Примите актуальные редакции, чтобы продолжить работу в кабинете."
        onLogout={() => {
          clearTokens();
          window.location.href = "/";
        }}
      >
        <section className="owner__block owner__legal-gate">
          <ul>
            {legalPending.map((d) => (
              <li key={d.kind}>
                <a href={legalHref(d.kind)} target="_blank" rel="noreferrer">
                  {d.title}
                </a>{" "}
                — редакция {d.version} от {d.published_at}
              </li>
            ))}
          </ul>
          {legalPending.map((d) => (
            <label className="field field--check" key={d.kind}>
              <input
                type="checkbox"
                checked={Boolean(legalChecked[d.kind])}
                onChange={(e) =>
                  setLegalChecked((prev) => ({ ...prev, [d.kind]: e.target.checked }))
                }
              />
              <span>{legalConsentText(d.kind)}</span>
            </label>
          ))}
          {legalError && <p className="owner__error">{legalError}</p>}
          <button
            className="button"
            onClick={() => void acceptLegal()}
            disabled={legalBusy || !allLegalChecked}
          >
            {legalBusy ? "Сохраняем…" : "Принимаю и продолжаю"}
          </button>
        </section>
      </OwnerShell>
    );
  }

  return (
    <OwnerShell
      title={brand || "Личный кабинет"}
      subtitle={
        points.length === 0
          ? "Создайте первую точку и включите первый месяц — точка появится у гостей."
          : `${brand ? `${brand} · ` : ""}Точек: ${points.length} · бариста: ${baristas.length}`
      }
      onLogout={() => {
        const t = loadTokens();
        if (t) void api("/auth/logout", { body: { refresh_token: t.refresh } });
        clearTokens();
        window.location.href = "/";
      }}
    >
      <section className="owner__block">
        <h3>Аналитика</h3>
        <p className="owner__hint">
          Заказы, выручка, соблюдение дедлайнов, причины отмен и загрузка по часам —
          только по вашим точкам.
        </p>
        <a className="button button--ghost" href="/owner/analytics">
          Открыть аналитику →
        </a>
      </section>

      {profileOk && (
        <section className="owner__block">
          <h3>Кофейня</h3>
          <BrandForm
            brand={brand}
            cancelEnabled={cancelEnabled}
            onSaved={async (name, enabled) => {
              setBrand(name);
              setCancelEnabled(enabled);
              setNotice("Настройки кофейни сохранены.");
            }}
          />
        </section>
      )}

      <section className="owner__block">
        <h3>Тариф</h3>
        <div className="tariffs">
          {TARIFFS.map((t) => (
            <div className="tariff" key={t.name}>
              <p className="tariff__name">{t.name}</p>
              <p className="tariff__price">{t.price}</p>
              <p className="tariff__note">{t.note}</p>
            </div>
          ))}
        </div>
        <p className="owner__hint">
          Без комиссии с заказа: скидки гостям остаются вашим бюджетом.
          Вопросы — <a href={`mailto:${CONTACT}`}>{CONTACT}</a>.
        </p>
      </section>

      <section className="owner__block">
        <h3>Точки</h3>
        {points.length === 0 && <p className="owner__hint">Пока ни одной точки.</p>}
        <div className="list">
          {points.map((p) => (
            <PointRow
              key={p.id}
              point={p}
              onChanged={async (msg) => {
                setNotice(msg);
                const t = loadTokens();
                if (t) await refreshData(t.access);
              }}
            />
          ))}
        </div>
        <AddPointForm
          hasPoints={points.length > 0}
          onCreated={async (msg) => {
            setNotice(msg);
            const t = loadTokens();
            if (t) await refreshData(t.access);
          }}
        />
      </section>

      <section className="owner__block">
        <h3>Бариста</h3>
        <p className="owner__hint owner__hint--tight">
          Фиксированной точки у аккаунта нет: один бариста может работать на
          разных точках. Откройте «График» и расставьте смены по дням. Если на
          точке нет смены, точка закрыта для гостей.
        </p>
        {baristas.length === 0 && <p className="owner__hint">Рабочих аккаунтов пока нет.</p>}
        <div className="list">
          {baristas.map((b) => (
            <BaristaRow
              key={b.id}
              barista={b}
              points={points}
              onChanged={async (msg) => {
                setNotice(msg);
                const t = loadTokens();
                if (t) await refreshData(t.access);
              }}
            />
          ))}
        </div>
        <AddBaristaForm
          points={points}
          onCreated={async () => {
            setNotice(
              "Бариста создан. Пароль больше не показывается — если забыли, задайте новый через «Изменить».",
            );
            const t = loadTokens();
            if (t) await refreshData(t.access);
          }}
        />
      </section>

      {notice && <p className="owner__hint">{notice}</p>}
    </OwnerShell>
  );
}

// Название кофейни — общее для кабинета, не привязано к точке. Точки
// сохраняют свои витринные названия, бренд показывается гостям рядом с ними.
// Здесь же — общая настройка кофейни: может ли бариста отменять заказы.
function BrandForm({
  brand,
  cancelEnabled,
  onSaved,
}: {
  brand: string;
  cancelEnabled: boolean;
  onSaved: (name: string, cancelEnabled: boolean) => void | Promise<void>;
}) {
  const [name, setName] = useState(brand);
  const [enabled, setEnabled] = useState(cancelEnabled);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => setName(brand), [brand]);
  useEffect(() => setEnabled(cancelEnabled), [cancelEnabled]);

  const dirty = name.trim() !== brand || enabled !== cancelEnabled;

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const res = await api<{ brand_name: string; cancel_enabled: boolean }>("/admin/profile", {
        method: "PATCH",
        body: { brand_name: name.trim(), cancel_enabled: enabled },
        token: loadTokens()?.access,
      });
      setName(res.brand_name);
      setEnabled(res.cancel_enabled);
      await onSaved(res.brand_name, res.cancel_enabled);
    } catch (err) {
      setError(err instanceof Error ? err.message : "ошибка сети");
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="owner__form owner__form--plain" onSubmit={submit}>
      <p className="owner__hint">
        Как называется ваша кофейня. Это главное имя бренда — точки ниже сохраняют
        свои названия (например, «на Ленина»).
      </p>
      <div className="owner__row">
        <label className="field" style={{ flex: "1 1 280px" }}>
          <span>Название кофейни</span>
          <input
            value={name}
            maxLength={80}
            onChange={(e) => setName(e.target.value)}
            placeholder="coffeely"
          />
        </label>
      </div>
      <label className="field field--check">
        <input
          type="checkbox"
          checked={enabled}
          onChange={(e) => setEnabled(e.target.checked)}
        />
        <span>
          Разрешить баристе отменять заказы. Отмена всегда требует причины, а
          готовый заказ после 10 минут ожидания можно утилизировать в любом случае.
        </span>
      </label>
      {error && <p className="owner__error">{error}</p>}
      <button className="button" disabled={busy || !dirty}>
        {busy ? "Сохраняем…" : "Сохранить"}
      </button>
    </form>
  );
}

function OwnerLogin({ onDone, notice }: { onDone: () => void | Promise<void>; notice?: string | null }) {
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const data = await api<{ tokens: { access_token: string; refresh_token: string } }>(
        "/owners/login",
        { body: { email: email.trim(), password } },
      );
      saveTokens(authResponse(data.tokens));
      await onDone();
    } catch (err) {
      setError(err instanceof Error ? err.message : "ошибка сети");
    } finally {
      setBusy(false);
    }
  }

  return (
    <OwnerShell title="Вход в кабинет" subtitle="Для владельцев кофеен. Доступ открывается по заявке после проверки данных и заключения договора.">
      {notice && <p className="owner__notice">{notice}</p>}
      <form className="owner__form" onSubmit={submit}>
        <label className="field">
          <span>Email</span>
          <input type="email" required value={email} onChange={(e) => setEmail(e.target.value)} />
        </label>
        <label className="field">
          <span>Пароль</span>
          <input type="password" required value={password} onChange={(e) => setPassword(e.target.value)} />
        </label>
        {error && <p className="owner__error">{error}</p>}
        <button className="button button--wide" disabled={busy}>
          {busy ? "Входим…" : "Войти"}
        </button>
      </form>
      <p className="owner__hint">
        Ещё не подключены?{" "}
        <a href={publicHref("/apply")} className="owner__link">
          Оставить заявку на подключение
        </a>
      </p>
    </OwnerShell>
  );
}

type MenuDraftAddon = {
  key: string;
  title: string;
  price: string;
  prep: string;
};

type MenuDraftRow = {
  key: string;
  title: string;
  price: string;
  prep: string;
  addons: MenuDraftAddon[];
};

type PointForm = {
  title: string;
  address: string;
  lat: number | null;
  lng: number | null;
  workStart: string;
  workEnd: string;
  acceptEta: string;
  breaks: Break[];
  menu: MenuDraftRow[];
};

let draftKey = 0;
let addonDraftKey = 0;
function emptyAddonRow(): MenuDraftAddon {
  addonDraftKey += 1;
  return { key: `addon-${addonDraftKey}`, title: "", price: "", prep: "0" };
}
function emptyMenuRow(): MenuDraftRow {
  draftKey += 1;
  return { key: `row-${draftKey}`, title: "", price: "", prep: "180", addons: [] };
}

function AddPointForm({
  hasPoints,
  onCreated,
}: {
  hasPoints: boolean;
  onCreated: (msg: string) => void | Promise<void>;
}) {
  const [open, setOpen] = useState(!hasPoints);
  const [form, setForm] = useState<PointForm>({
    title: "",
    address: "",
    lat: null,
    lng: null,
    workStart: "08:00",
    workEnd: "20:00",
    acceptEta: "5",
    breaks: [],
    menu: [emptyMenuRow()],
  });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  type TextKey = Exclude<keyof PointForm, "lat" | "lng" | "breaks" | "menu">;
  const set = (k: TextKey) => (e: { target: { value: string } }) =>
    setForm((f) => ({ ...f, [k]: e.target.value }));

  function updateRow(key: string, patch: Partial<MenuDraftRow>) {
    setForm((f) => ({
      ...f,
      menu: f.menu.map((row) => (row.key === key ? { ...row, ...patch } : row)),
    }));
  }

  function updateAddon(menuKey: string, addonKey: string, patch: Partial<MenuDraftAddon>) {
    setForm((f) => ({
      ...f,
      menu: f.menu.map((row) =>
        row.key === menuKey
          ? {
              ...row,
              addons: row.addons.map((a) => (a.key === addonKey ? { ...a, ...patch } : a)),
            }
          : row,
      ),
    }));
  }

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);

    if (!form.address.trim()) {
      setError("Укажите адрес точки");
      setBusy(false);
      return;
    }
    if (form.lat == null || form.lng == null) {
      setError("Поставьте пин на карте — без координат точка не появится на карте у гостей");
      setBusy(false);
      return;
    }

    // Пустые строки меню не отправляем: владелец может создать точку и
    // наполнить меню позже через «Товары».
    const filled = form.menu.filter((row) => row.title.trim() || row.price.trim());
    const menu = filled.map((row) => ({
      title: row.title.trim(),
      price_minor: rubToMinor(row.price),
      prep_seconds: Number(row.prep),
      // Пустые добавки не отправляем — набор у товара может быть любым.
      addons: row.addons
        .filter((a) => a.title.trim() || a.price.trim())
        .map((a) => ({
          title: a.title.trim(),
          price_minor: rubToMinor(a.price),
          prep_seconds: Number(a.prep),
        })),
    }));
    const badMenu = menu.some(
      (m) => !m.title || !Number.isFinite(m.price_minor) || m.price_minor <= 0 ||
        !Number.isFinite(m.prep_seconds) || m.prep_seconds <= 0,
    );
    const badAddon = menu.some((m) =>
      m.addons.some(
        (a) => !a.title || !Number.isFinite(a.price_minor) || a.price_minor < 0 ||
          !Number.isFinite(a.prep_seconds) || a.prep_seconds < 0,
      ),
    );
    if (badMenu) {
      setError("Товар: нужны название, цена в рублях и время приготовления в секундах");
      setBusy(false);
      return;
    }
    if (badAddon) {
      setError("Добавка: нужны название и цена в рублях (время — 0 или больше)");
      setBusy(false);
      return;
    }

    try {
      await api("/admin/points", {
        token: loadTokens()?.access,
        body: {
          title: form.title.trim(),
          address: form.address.trim(),
          ...(form.lat != null && form.lng != null
            ? { lat: form.lat, lng: form.lng }
            : {}),
          work_start: form.workStart,
          work_end: form.workEnd,
          accept_eta_minutes: Number(form.acceptEta),
          breaks: cleanBreaks(form.breaks),
          menu,
        },
      });
      setForm((f) => ({
        ...f,
        title: "",
        address: "",
        lat: null,
        lng: null,
        menu: [emptyMenuRow()],
      }));
      setOpen(false);
      await onCreated("Точка создана. Включите первый месяц — и точка появится у гостей.");
    } catch (err) {
      setError(err instanceof Error ? err.message : "ошибка сети");
    } finally {
      setBusy(false);
    }
  }

  if (!open) {
    return (
      <div className="owner__add-point owner__add-point--collapsed">
        <div>
          <p className="owner__add-point-title">Новая точка</p>
          <p className="owner__add-point-note">
            Название, адрес и пин на карте, часы работы и меню. Включите первый
            месяц — точка появится в приложении.
          </p>
        </div>
        <button type="button" className="button button--accent" onClick={() => setOpen(true)}>
          + Добавить точку
        </button>
      </div>
    );
  }

  return (
    <div className="owner__add-point">
      <div className="owner__add-point-head">
        <p className="owner__add-point-title">Новая точка</p>
        {hasPoints && (
          <button type="button" className="button button--ghost" onClick={() => setOpen(false)}>
            Свернуть
          </button>
        )}
      </div>
      <p className="owner__add-point-note">
        Чем наполните — тем и будет торговать точка. Меню можно добавить сейчас
        или позже кнопкой «Товары».
      </p>
      <form className="owner__form owner__form--plain" onSubmit={submit}>
        <div className="owner__grid">
          <label className="field">
            <span>Название точки</span>
            <input required value={form.title} onChange={set("title")} placeholder="coffeely на Ленина" />
          </label>
          <label className="field">
            <span>Адрес</span>
            <input
              required
              value={form.address}
              onChange={set("address")}
              placeholder="ул. Ленина, 1"
            />
          </label>
          <label className="field">
            <span>Начало работы</span>
            <input type="time" required value={form.workStart} onChange={set("workStart")} />
          </label>
          <label className="field">
            <span>Конец работы</span>
            <input type="time" required value={form.workEnd} onChange={set("workEnd")} />
          </label>
          <p className="owner__hint owner__hint--tight" style={{ gridColumn: "1 / -1", margin: 0 }}>
            Время идёт вперёд: если конец раньше начала, точка работает через полночь
            (06:00–01:00 — 19 часов). Одинаковое время — круглосуточно.
          </p>
          <label className="field">
            <span>Бариста возьмёт заказ, мин</span>
            <input
              type="number"
              min={0}
              max={180}
              required
              value={form.acceptEta}
              onChange={set("acceptEta")}
            />
          </label>
        </div>

        <div className="owner__map-picker">
          <p className="owner__menu-editor-title">Где точка на карте</p>
          <p className="owner__hint owner__hint--tight">
            Найдите адрес на карте и поставьте пин — по нему точка показывается
            гостям на карте. Пин можно изменить в любой момент.
          </p>
          <PointsMap
            mode="picker"
            value={form.lat != null && form.lng != null ? { lat: form.lat, lng: form.lng } : null}
            onChange={(lat, lng) => setForm((f) => ({ ...f, lat, lng }))}
            height={320}
          />
          <p className="owner__hint owner__hint--tight">
            {form.lat != null && form.lng != null
              ? `Координаты: ${form.lat.toFixed(6)}, ${form.lng.toFixed(6)}`
              : "Пин не поставлен — без него точка не появится на карте."}
          </p>
        </div>

        <BreaksEditor
          breaks={form.breaks}
          onChange={(breaks) => setForm((f) => ({ ...f, breaks }))}
        />

        <div className="owner__menu-editor">
          <p className="owner__menu-editor-title">Меню</p>
          <p className="owner__hint owner__hint--tight">
            Название, цена в рублях и сколько секунд готовится напиток. К товару
            можно сразу добавить добавки — сироп, молоко, доп. шот.
          </p>
          {form.menu.map((row) => (
            <div className="owner__menu-item" key={row.key}>
              <div className="owner__menu-edit-row">
                <label className="field">
                  <span>Название</span>
                  <input
                    value={row.title}
                    onChange={(e) => updateRow(row.key, { title: e.target.value })}
                    placeholder="Капучино"
                  />
                </label>
                <label className="field">
                  <span>Цена, ₽</span>
                  <input
                    inputMode="decimal"
                    value={row.price}
                    onChange={(e) => updateRow(row.key, { price: e.target.value })}
                    placeholder="250"
                  />
                </label>
                <label className="field">
                  <span>Готовить, сек</span>
                  <input
                    type="number"
                    min={1}
                    value={row.prep}
                    onChange={(e) => updateRow(row.key, { prep: e.target.value })}
                  />
                </label>
                <button
                  type="button"
                  className="button button--ghost owner__menu-remove"
                  onClick={() =>
                    setForm((f) => ({
                      ...f,
                      menu: f.menu.length > 1
                        ? f.menu.filter((x) => x.key !== row.key)
                        : [emptyMenuRow()],
                    }))
                  }
                >
                  Убрать
                </button>
              </div>
              <div className="owner__item-addons">
                <p className="owner__hint owner__hint--tight">
                  Добавки к «{row.title.trim() || "товару"}» — необязательно.
                </p>
                {row.addons.map((a) => (
                  <div className="owner__menu-edit-row" key={a.key}>
                    <label className="field">
                      <span>Добавка</span>
                      <input
                        value={a.title}
                        onChange={(e) => updateAddon(row.key, a.key, { title: e.target.value })}
                        placeholder="Овсяное молоко"
                      />
                    </label>
                    <label className="field">
                      <span>Цена, ₽</span>
                      <input
                        inputMode="decimal"
                        value={a.price}
                        onChange={(e) => updateAddon(row.key, a.key, { price: e.target.value })}
                        placeholder="60"
                      />
                    </label>
                    <label className="field">
                      <span>Готовить, сек</span>
                      <input
                        type="number"
                        min={0}
                        value={a.prep}
                        onChange={(e) => updateAddon(row.key, a.key, { prep: e.target.value })}
                      />
                    </label>
                    <button
                      type="button"
                      className="button button--ghost owner__menu-remove"
                      onClick={() =>
                        updateRow(row.key, {
                          addons: row.addons.filter((x) => x.key !== a.key),
                        })
                      }
                    >
                      Убрать
                    </button>
                  </div>
                ))}
                <button
                  type="button"
                  className="button button--ghost"
                  onClick={() =>
                    updateRow(row.key, { addons: [...row.addons, emptyAddonRow()] })
                  }
                >
                  + Добавка
                </button>
              </div>
            </div>
          ))}
          <button
            type="button"
            className="button button--ghost"
            onClick={() => setForm((f) => ({ ...f, menu: [...f.menu, emptyMenuRow()] }))}
          >
            + Ещё товар
          </button>
        </div>

        {error && <p className="owner__error">{error}</p>}
        <button className="button button--accent button--wide" disabled={busy}>
          {busy ? "Создаём…" : "Создать точку"}
        </button>
      </form>
    </div>
  );
}

// BreaksEditor — перерывы точки (обед, техпауза): в это время гости видят
// «перерыв», а движок ёмкости не выдаёт окна.
function BreaksEditor({
  breaks,
  onChange,
}: {
  breaks: Break[];
  onChange: (breaks: Break[]) => void;
}) {
  return (
    <div className="owner__breaks">
      <p className="owner__menu-editor-title">Перерывы</p>
      <p className="owner__hint owner__hint--tight">
        В перерыв точка не принимает заказы: гости увидят время, когда откроется.
      </p>
      {breaks.length === 0 && <p className="owner__hint owner__hint--tight">Без перерывов.</p>}
      {breaks.map((b, i) => (
        <div className="owner__break-row" key={`break-${i}`}>
          <label className="field">
            <span>Начало</span>
            <input
              type="time"
              value={b.start}
              onChange={(e) =>
                onChange(breaks.map((x, j) => (j === i ? { ...x, start: e.target.value } : x)))
              }
            />
          </label>
          <label className="field">
            <span>Конец</span>
            <input
              type="time"
              value={b.end}
              onChange={(e) =>
                onChange(breaks.map((x, j) => (j === i ? { ...x, end: e.target.value } : x)))
              }
            />
          </label>
          <button
            type="button"
            className="button button--ghost"
            onClick={() => onChange(breaks.filter((_, j) => j !== i))}
          >
            Убрать
          </button>
        </div>
      ))}
      <button
        type="button"
        className="button button--ghost"
        onClick={() => onChange([...breaks, { start: "13:00", end: "13:30" }])}
      >
        + Добавить перерыв
      </button>
    </div>
  );
}

/* --------------------- Редактирование точки и меню ----------------------- */

function PointRow({
  point,
  onChanged,
}: {
  point: Point;
  onChanged: (msg: string) => void | Promise<void>;
}) {
  const [editing, setEditing] = useState(false);
  const [menuOpen, setMenuOpen] = useState(false);
  const [resubmitBusy, setResubmitBusy] = useState(false);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const cap = point.capacity_config ?? {
    work_start: "08:00",
    work_end: "20:00",
    breaks: [],
    accept_eta_minutes: 5,
  };
  const status = point.verification_status ?? "approved";

  async function resubmit() {
    setResubmitBusy(true);
    try {
      await api(`/admin/points/${point.id}/resubmit`, {
        method: "POST",
        token: loadTokens()?.access,
      });
      await onChanged("Точка снова отправлена на проверку (обычно 1–2 дня) — после подтверждения адреса включите первый месяц.");
    } catch (err) {
      await onChanged(err instanceof Error ? err.message : "не удалось отправить на проверку");
    } finally {
      setResubmitBusy(false);
    }
  }

  async function remove() {
    if (!window.confirm(
      `Удалить точку «${point.title}»? Она исчезнет из кабинета, приложения и карты. ` +
      "История заказов сохранится в аналитике.",
    )) {
      return;
    }
    setDeleteBusy(true);
    try {
      await api(`/admin/points/${point.id}`, {
        method: "DELETE",
        token: loadTokens()?.access,
      });
      await onChanged("Точка удалена.");
    } catch (err) {
      await onChanged(err instanceof Error ? err.message : "не удалось удалить точку");
    } finally {
      setDeleteBusy(false);
    }
  }

  return (
    <div className="list__row list__row--stack">
      <div className="owner__point-head">
        <div className="owner__point-main">
          <strong>{point.title}</strong>
          {point.address ? <span className="badge"> · {point.address}</span> : null}
          {point.lat == null || point.lng == null ? (
            <span className="badge"> · не отображается у клиентов: нет координат</span>
          ) : null}
          {!point.is_active ? <span className="badge"> · выключена</span> : null}
          {status === "pending" ? <span className="badge badge--pending"> · на проверке</span> : null}
          {status === "rejected" ? <span className="badge badge--rejected"> · отклонена</span> : null}
          {status === "approved" ? <span className="badge badge--approved"> · подтверждена</span> : null}
          {point.billing_status === "active" ? (
            <span className="badge badge--approved"> · оплачено до {fmtDate(point.paid_until)}</span>
          ) : null}
          {point.billing_status === "trial" ? (
            <span className="badge"> · первый месяц до {fmtDate(point.trial_ends_at)}</span>
          ) : null}
          {point.billing_status === "suspended" && status === "approved" ? (
            <span className={point.trial_used ? "badge badge--rejected" : "badge badge--pending"}>
              {point.trial_used ? " · не оплачена" : " · первый месяц не активирован"}
            </span>
          ) : null}
        </div>
        <div className="owner__point-actions">
          {status === "approved" ? (
            <a className="button button--ghost" href={`/owner/billing?point=${point.id}`}>
              Оплатить
            </a>
          ) : null}
          <button
            type="button"
            className="button button--ghost"
            onClick={() => setEditing((v) => !v)}
          >
            {editing ? "Отмена" : "Изменить"}
          </button>
          <button
            type="button"
            className="button button--ghost"
            onClick={() => setMenuOpen((v) => !v)}
          >
            {menuOpen ? "Скрыть меню" : "Товары и добавки"}
          </button>
          <button
            type="button"
            className="button button--ghost owner__danger"
            disabled={deleteBusy}
            onClick={() => void remove()}
          >
            {deleteBusy ? "Удаляем…" : "Удалить"}
          </button>
        </div>
      </div>
      <p className="owner__point-meta badge">
        {workHoursLabel(cap.work_start, cap.work_end)}
        {(cap.breaks?.length ?? 0) > 0
          ? ` · перерывы ${cap.breaks!.map((b) => `${b.start}–${b.end}`).join(", ")}`
          : ""}
        {` · бариста берёт заказ за ${cap.accept_eta_minutes ?? 5} мин`}
      </p>
      {status === "pending" && (
        <p className="owner__hint owner__hint--tight">
          Проверяем адрес и пин на карте — обычно 1–2 дня. После проверки
          останется включить первый месяц, и точка появится у гостей.
        </p>
      )}
      {status === "rejected" && (
        <div className="owner__status-note">
          <p className="owner__error">
            Точка отклонена{point.verification_note ? `: ${point.verification_note}` : "."}
          </p>
          <p className="owner__hint owner__hint--tight">
            Исправьте адрес или пин в «Изменить» и отправьте снова, либо отправьте
            заявку повторно, если с адресом всё в порядке.
          </p>
          <button
            type="button"
            className="button button--ghost"
            disabled={resubmitBusy}
            onClick={() => void resubmit()}
          >
            {resubmitBusy ? "Отправляем…" : "Отправить на проверку снова"}
          </button>
        </div>
      )}
      {editing && (
        <EditPointForm
          point={point}
          onSaved={async (msg) => {
            setEditing(false);
            await onChanged(msg ?? "Точка обновлена.");
          }}
        />
      )}
      {menuOpen && <PointMenu point={point} />}
    </div>
  );
}

function EditPointForm({ point, onSaved }: { point: Point; onSaved: (msg?: string) => void | Promise<void> }) {
  const cap = point.capacity_config ?? {
    work_start: "08:00",
    work_end: "20:00",
    breaks: [],
    accept_eta_minutes: 5,
  };
  const [form, setForm] = useState({
    title: point.title,
    address: point.address,
    lat: point.lat ?? null,
    lng: point.lng ?? null,
    workStart: cap.work_start,
    workEnd: cap.work_end,
    acceptEta: String(cap.accept_eta_minutes ?? 5),
    active: point.is_active,
  });
  const [breaks, setBreaks] = useState<Break[]>(cap.breaks ?? []);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  type TextKey = "title" | "address" | "workStart" | "workEnd" | "acceptEta";
  const set = (k: TextKey) => (e: { target: { value: string } }) =>
    setForm((f) => ({ ...f, [k]: e.target.value }));

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const updated = await api<Point>(`/admin/points/${point.id}`, {
        method: "PATCH",
        token: loadTokens()?.access,
        body: {
          title: form.title.trim(),
          address: form.address.trim(),
          ...(form.lat != null && form.lng != null
            ? { lat: form.lat, lng: form.lng }
            : {}),
          work_start: form.workStart,
          work_end: form.workEnd,
          accept_eta_minutes: Number(form.acceptEta),
          breaks: cleanBreaks(breaks),
          is_active: form.active,
        },
      });
      if (updated.verification_status === "pending") {
        await onSaved("Изменения сохранены — точка на проверке. Появится в приложении после подтверждения.");
      } else {
        await onSaved("Точка обновлена.");
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : "ошибка сети");
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="owner__form" onSubmit={submit}>
      <div className="owner__grid">
        <label className="field">
          <span>Название точки</span>
          <input required value={form.title} onChange={set("title")} />
        </label>
        <label className="field">
          <span>Адрес</span>
          <input value={form.address} onChange={set("address")} />
        </label>
        <label className="field">
          <span>Начало работы</span>
          <input type="time" required value={form.workStart} onChange={set("workStart")} />
        </label>
        <label className="field">
          <span>Конец работы</span>
          <input type="time" required value={form.workEnd} onChange={set("workEnd")} />
        </label>
        <p className="owner__hint owner__hint--tight" style={{ gridColumn: "1 / -1", margin: 0 }}>
          Время идёт вперёд: если конец раньше начала, точка работает через полночь
          (06:00–01:00 — 19 часов). Одинаковое время — круглосуточно.
        </p>
        <label className="field">
          <span>Бариста возьмёт заказ, мин</span>
          <input
            type="number"
            min={0}
            max={180}
            required
            value={form.acceptEta}
            onChange={set("acceptEta")}
          />
        </label>
      </div>

      <div className="owner__map-picker">
        <p className="owner__menu-editor-title">Где точка на карте</p>
        <p className="owner__hint owner__hint--tight">
          Найдите адрес на карте и поставьте пин. Если вы стоите в кофейне,
          нажмите «Найти меня», затем «Поставить пин здесь». Без координат
          точка не появится на карте у гостей, но останется в списке.
        </p>
        <PointsMap
          mode="picker"
          value={form.lat != null && form.lng != null ? { lat: form.lat, lng: form.lng } : null}
          onChange={(lat, lng) => setForm((f) => ({ ...f, lat, lng }))}
          height={320}
        />
        <p className="owner__hint owner__hint--tight">
          {form.lat != null && form.lng != null
            ? `Координаты: ${form.lat.toFixed(6)}, ${form.lng.toFixed(6)}`
            : "Пин не поставлен — точку не будет видно на карте."}
        </p>
      </div>

      <BreaksEditor breaks={breaks} onChange={setBreaks} />

      <label className="field field--check">
        <input
          type="checkbox"
          checked={form.active}
          onChange={(e) => setForm((f) => ({ ...f, active: e.target.checked }))}
        />
        <span>Точка активна — видна гостям и принимает заказы</span>
      </label>
      {error && <p className="owner__error">{error}</p>}
      <button className="button" disabled={busy}>
        {busy ? "Сохраняем…" : "Сохранить точку"}
      </button>
    </form>
  );
}

function PointMenu({ point }: { point: Point }) {
  const [items, setItems] = useState<MenuItem[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [title, setTitle] = useState("");
  const [price, setPrice] = useState("");
  const [prep, setPrep] = useState("180");
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    void (async () => {
      try {
        const res = await api<{ items: MenuItem[] }>(`/admin/points/${point.id}/menu`, {
          token: loadTokens()?.access,
        });
        setItems((res.items ?? []).map((it) => ({ ...it, addons: it.addons ?? [] })));
      } catch (err) {
        setError(err instanceof Error ? err.message : "ошибка сети");
      }
    })();
  }, [point.id]);

  async function add(e: FormEvent) {
    e.preventDefault();
    const priceMinor = rubToMinor(price);
    if (
      !title.trim() ||
      !Number.isFinite(priceMinor) ||
      priceMinor <= 0 ||
      !Number.isFinite(Number(prep)) ||
      Number(prep) <= 0
    ) {
      setError("Заполните название, цену в рублях и время приготовления в секундах");
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const item = await api<MenuItem>(`/admin/points/${point.id}/menu`, {
        body: { title: title.trim(), price_minor: priceMinor, prep_seconds: Number(prep) },
        token: loadTokens()?.access,
      });
      const created = { ...item, addons: item.addons ?? [] };
      setItems((cur) =>
        cur
          ? [...cur, created].sort((a, b) => a.title.localeCompare(b.title, "ru"))
          : [created],
      );
      setTitle("");
      setPrice("");
    } catch (err) {
      setError(err instanceof Error ? err.message : "ошибка сети");
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="owner__menu">
      <p className="owner__hint">
        Товары точки: цена и время приготовления влияют на расчёт времени готовности.
        Добавки настраиваются у каждого товара отдельно — у каких-то их может не быть.
      </p>
      {error && <p className="owner__error">{error}</p>}
      {items === null ? (
        <p className="owner__hint">Загружаем меню…</p>
      ) : items.length === 0 ? (
        <p className="owner__hint">Позиций пока нет.</p>
      ) : (
        <div className="owner__menu-list">
          {items.map((it) => (
            <MenuItemRow
              key={it.id}
              item={it}
              onSaved={(updated) =>
                setItems((cur) => cur && cur.map((x) => (x.id === updated.id ? updated : x)))
              }
            />
          ))}
        </div>
      )}
      <form className="owner__form" onSubmit={add}>
        <div className="owner__menu-row">
          <label className="field">
            <span>Новый товар</span>
            <input value={title} onChange={(e) => setTitle(e.target.value)} placeholder="Флэт уайт" />
          </label>
          <label className="field">
            <span>Цена, ₽</span>
            <input inputMode="decimal" value={price} onChange={(e) => setPrice(e.target.value)} placeholder="280" />
          </label>
          <label className="field">
            <span>Готовить, сек</span>
            <input type="number" min={1} value={prep} onChange={(e) => setPrep(e.target.value)} />
          </label>
        </div>
        <button className="button" disabled={busy}>
          {busy ? "Добавляем…" : "Добавить товар"}
        </button>
      </form>
    </div>
  );
}

function MenuItemRow({ item, onSaved }: { item: MenuItem; onSaved: (item: MenuItem) => void }) {
  const [title, setTitle] = useState(item.title);
  const [price, setPrice] = useState(minorToRub(item.price_minor));
  const [prep, setPrep] = useState(String(item.prep_seconds));
  const [addons, setAddons] = useState<Addon[]>(item.addons ?? []);
  const [addonsOpen, setAddonsOpen] = useState(false);
  const [addonTitle, setAddonTitle] = useState("");
  const [addonPrice, setAddonPrice] = useState("");
  const [addonPrep, setAddonPrep] = useState("0");
  const [addonBusy, setAddonBusy] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function save(patch: Record<string, unknown>) {
    setBusy(true);
    setError(null);
    try {
      const updated = await api<MenuItem>(`/admin/menu/${item.id}`, {
        method: "PATCH",
        body: patch,
        token: loadTokens()?.access,
      });
      onSaved({ ...updated, addons });
    } catch (err) {
      setError(err instanceof Error ? err.message : "ошибка сети");
    } finally {
      setBusy(false);
    }
  }

  async function saveFields(e: FormEvent) {
    e.preventDefault();
    const priceMinor = rubToMinor(price);
    if (
      !title.trim() ||
      !Number.isFinite(priceMinor) ||
      priceMinor <= 0 ||
      !Number.isFinite(Number(prep)) ||
      Number(prep) <= 0
    ) {
      setError("Проверьте название, цену и время приготовления");
      return;
    }
    await save({ title: title.trim(), price_minor: priceMinor, prep_seconds: Number(prep) });
  }

  async function addAddon(e: FormEvent) {
    e.preventDefault();
    const priceMinor = rubToMinor(addonPrice || "0");
    if (
      !addonTitle.trim() ||
      !Number.isFinite(priceMinor) ||
      priceMinor < 0 ||
      !Number.isFinite(Number(addonPrep)) ||
      Number(addonPrep) < 0
    ) {
      setError("Добавка: нужно название, цена в рублях (0 — бесплатно) и время в секундах");
      return;
    }
    setAddonBusy(true);
    setError(null);
    try {
      const addon = await api<Addon>(`/admin/menu/${item.id}/addons`, {
        body: {
          title: addonTitle.trim(),
          price_minor: priceMinor,
          prep_seconds: Number(addonPrep),
        },
        token: loadTokens()?.access,
      });
      setAddons((cur) =>
        [...cur, addon].sort((a, b) => a.title.localeCompare(b.title, "ru")),
      );
      setAddonTitle("");
      setAddonPrice("");
      setAddonPrep("0");
    } catch (err) {
      setError(err instanceof Error ? err.message : "ошибка сети");
    } finally {
      setAddonBusy(false);
    }
  }

  return (
    <div className="owner__menu-item">
      <form onSubmit={saveFields}>
        <div className="owner__menu-row">
          <label className="field">
            <span>Название</span>
            <input required value={title} onChange={(e) => setTitle(e.target.value)} />
          </label>
          <label className="field">
            <span>Цена, ₽</span>
            <input inputMode="decimal" required value={price} onChange={(e) => setPrice(e.target.value)} />
          </label>
          <label className="field">
            <span>Готовить, сек</span>
            <input type="number" min={1} required value={prep} onChange={(e) => setPrep(e.target.value)} />
          </label>
        </div>
        <div className="owner__row">
          <button className="button" disabled={busy}>
            {busy ? "Сохраняем…" : "Сохранить"}
          </button>
          <button
            type="button"
            className="button button--ghost"
            disabled={busy}
            onClick={() => void save({ is_available: !item.is_available })}
          >
            {item.is_available ? "Скрыть из меню" : "Вернуть в продажу"}
          </button>
          <button
            type="button"
            className="button button--ghost"
            onClick={() => setAddonsOpen((v) => !v)}
          >
            {addonsOpen
              ? "Свернуть добавки"
              : `Добавки${addons.length > 0 ? ` · ${addons.length}` : " · нет"}`}
          </button>
          <span className="badge">{item.is_available ? "в продаже" : "скрыт"}</span>
        </div>
      </form>

      {addonsOpen && (
        <div className="owner__item-addons">
          <p className="owner__hint owner__hint--tight">
            Добавки только к «{item.title}»: сироп, молоко, доп. шот. Гость выбирает
            их при заказе, цена прибавляется к чеку.
          </p>
          {addons.length === 0 ? (
            <p className="owner__hint owner__hint--tight">У этого товара добавок нет.</p>
          ) : (
            <div className="owner__addon-list">
              {addons.map((a) => (
                <AddonRow
                  key={a.id}
                  addon={a}
                  onSaved={(updated) =>
                    setAddons((cur) => cur.map((x) => (x.id === updated.id ? updated : x)))
                  }
                  onDeleted={(id) => setAddons((cur) => cur.filter((x) => x.id !== id))}
                />
              ))}
            </div>
          )}
          <form className="owner__menu-row owner__addon-add" onSubmit={addAddon}>
            <label className="field">
              <span>Новая добавка</span>
              <input
                value={addonTitle}
                onChange={(e) => setAddonTitle(e.target.value)}
                placeholder="Сироп карамель"
              />
            </label>
            <label className="field">
              <span>Цена, ₽</span>
              <input
                inputMode="decimal"
                value={addonPrice}
                onChange={(e) => setAddonPrice(e.target.value)}
                placeholder="40"
              />
            </label>
            <label className="field">
              <span>Готовить, сек</span>
              <input
                type="number"
                min={0}
                value={addonPrep}
                onChange={(e) => setAddonPrep(e.target.value)}
              />
            </label>
            <button className="button" disabled={addonBusy}>
              {addonBusy ? "Добавляем…" : "Добавить"}
            </button>
          </form>
        </div>
      )}
      {error && <p className="owner__error">{error}</p>}
    </div>
  );
}

/* ------------------------- Добавки к напиткам ---------------------------- */

function AddonRow({
  addon,
  onSaved,
  onDeleted,
}: {
  addon: Addon;
  onSaved: (addon: Addon) => void;
  onDeleted: (id: string) => void;
}) {
  const [title, setTitle] = useState(addon.title);
  const [price, setPrice] = useState(minorToRub(addon.price_minor));
  const [prep, setPrep] = useState(String(addon.prep_seconds));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function save(patch: Record<string, unknown>) {
    setBusy(true);
    setError(null);
    try {
      const updated = await api<Addon>(`/admin/addons/${addon.id}`, {
        method: "PATCH",
        body: patch,
        token: loadTokens()?.access,
      });
      onSaved(updated);
    } catch (err) {
      setError(err instanceof Error ? err.message : "ошибка сети");
    } finally {
      setBusy(false);
    }
  }

  async function saveFields(e: FormEvent) {
    e.preventDefault();
    const priceMinor = rubToMinor(price || "0");
    if (
      !title.trim() ||
      !Number.isFinite(priceMinor) ||
      priceMinor < 0 ||
      !Number.isFinite(Number(prep)) ||
      Number(prep) < 0
    ) {
      setError("Проверьте название, цену и время приготовления");
      return;
    }
    await save({ title: title.trim(), price_minor: priceMinor, prep_seconds: Number(prep) });
  }

  async function remove() {
    if (!window.confirm(`Убрать добавку «${addon.title}»?`)) return;
    setBusy(true);
    setError(null);
    try {
      await api(`/admin/addons/${addon.id}`, {
        method: "DELETE",
        token: loadTokens()?.access,
      });
      onDeleted(addon.id);
    } catch (err) {
      setError(err instanceof Error ? err.message : "ошибка сети");
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="owner__addon-item" onSubmit={saveFields}>
      <div className="owner__menu-row">
        <label className="field">
          <span>Добавка</span>
          <input required value={title} onChange={(e) => setTitle(e.target.value)} />
        </label>
        <label className="field">
          <span>Цена, ₽</span>
          <input inputMode="decimal" required value={price} onChange={(e) => setPrice(e.target.value)} />
        </label>
        <label className="field">
          <span>Готовить, сек</span>
          <input type="number" min={0} required value={prep} onChange={(e) => setPrep(e.target.value)} />
        </label>
      </div>
      <div className="owner__row">
        <button className="button" disabled={busy}>
          {busy ? "Сохраняем…" : "Сохранить"}
        </button>
        <button
          type="button"
          className="button button--ghost"
          disabled={busy}
          onClick={() => void save({ is_available: !addon.is_available })}
        >
          {addon.is_available ? "Скрыть" : "Вернуть"}
        </button>
        <button
          type="button"
          className="button button--ghost"
          disabled={busy}
          onClick={() => void remove()}
        >
          Убрать
        </button>
        <span className="badge">{addon.is_available ? "в продаже" : "скрыта"}</span>
      </div>
      {error && <p className="owner__error">{error}</p>}
    </form>
  );
}

/* ------------------ Редактирование аккаунта баристы --------------------- */

function BaristaRow({
  barista,
  points,
  onChanged,
}: {
  barista: Barista;
  points: Point[];
  onChanged: (msg: string) => void | Promise<void>;
}) {
  const [editing, setEditing] = useState(false);
  const [showSchedule, setShowSchedule] = useState(false);

  return (
    <div className="list__row list__row--stack">
      <div className="owner__row owner__row--between">
        <div>
          <strong>{barista.email}</strong>
        </div>
        <div className="owner__row owner__row--tight">
          <button
            type="button"
            className="button button--ghost"
            onClick={() => setShowSchedule((v) => !v)}
          >
            {showSchedule ? "Скрыть график" : "График"}
          </button>
          <button
            type="button"
            className="button button--ghost"
            onClick={() => setEditing((v) => !v)}
          >
            {editing ? "Отмена" : "Изменить"}
          </button>
        </div>
      </div>
      {editing && (
        <EditBaristaForm
          barista={barista}
          onSaved={async () => {
            setEditing(false);
            await onChanged("Аккаунт баристы обновлён.");
          }}
        />
      )}
      {showSchedule && <BaristaSchedule barista={barista} points={points} />}
    </div>
  );
}

/* -------------------------- График бариста ------------------------------ */

const MONTH_NAMES = [
  "январь", "февраль", "март", "апрель", "май", "июнь",
  "июль", "август", "сентябрь", "октябрь", "ноябрь", "декабрь",
];
const WEEKDAYS = ["Пн", "Вт", "Ср", "Чт", "Пт", "Сб", "Вс"];

function pad2(n: number): string {
  return String(n).padStart(2, "0");
}

function ymd(date: Date): string {
  return `${date.getFullYear()}-${pad2(date.getMonth() + 1)}-${pad2(date.getDate())}`;
}

// Календарь смен баристы: месяц, дни, точки и часы. Пустой день = бариста
// не работает, а точка с графиком в этот день закрыта для гостей.
function BaristaSchedule({
  barista,
  points,
}: {
  barista: Barista;
  points: Point[];
}) {
  const today = new Date();
  const [month, setMonth] = useState(() => new Date(today.getFullYear(), today.getMonth(), 1));
  const [selectedDate, setSelectedDate] = useState(() => ymd(today));
  const [shifts, setShifts] = useState<Shift[]>([]);
  const [pointId, setPointId] = useState(points[0]?.id ?? "");
  const [startsAt, setStartsAt] = useState("08:00");
  const [endsAt, setEndsAt] = useState("14:00");
  const [loading, setLoading] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const from = ymd(new Date(month.getFullYear(), month.getMonth(), 1));
  const to = ymd(new Date(month.getFullYear(), month.getMonth() + 1, 0));

  async function load() {
    setLoading(true);
    setError(null);
    try {
      const data = await api<{ shifts: Shift[] }>(
        `/admin/baristas/${barista.id}/shifts?from=${from}&to=${to}`,
        { token: loadTokens()?.access },
      );
      setShifts(data.shifts ?? []);
    } catch (err) {
      setError(err instanceof Error ? err.message : "не удалось загрузить график");
    } finally {
      setLoading(false);
    }
  }

  useEffect(() => {
    void load();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [barista.id, from, to]);

  useEffect(() => {
    if (!pointId && points.length > 0) setPointId(points[0].id);
  }, [pointId, points]);

  function moveMonth(delta: number) {
    setMonth((m) => new Date(m.getFullYear(), m.getMonth() + delta, 1));
    setSelectedDate("");
  }

  async function addShift(e: FormEvent) {
    e.preventDefault();
    if (!selectedDate || !pointId) return;
    setBusy(true);
    setError(null);
    try {
      await api<Shift>(`/admin/baristas/${barista.id}/shifts`, {
        method: "POST",
        token: loadTokens()?.access,
        body: {
          point_id: pointId,
          work_date: selectedDate,
          starts_at: startsAt,
          ends_at: endsAt,
        },
      });
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : "не удалось добавить смену");
    } finally {
      setBusy(false);
    }
  }

  async function removeShift(id: string) {
    setBusy(true);
    setError(null);
    try {
      await api(`/admin/shifts/${id}`, {
        method: "DELETE",
        token: loadTokens()?.access,
      });
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : "не удалось убрать смену");
    } finally {
      setBusy(false);
    }
  }

  const firstWeekday = (month.getDay() + 6) % 7; // календарь с понедельника
  const daysInMonth = new Date(month.getFullYear(), month.getMonth() + 1, 0).getDate();
  const cells: Array<Date | null> = [
    ...Array.from({ length: firstWeekday }, () => null),
    ...Array.from(
      { length: daysInMonth },
      (_, i) => new Date(month.getFullYear(), month.getMonth(), i + 1),
    ),
  ];
  const dayShifts = shifts.filter((s) => s.work_date === selectedDate);
  const todayKey = ymd(today);
  const totalMinutes = shifts.reduce(
    (sum, s) => sum + Math.max(0, hmToMinutes(s.ends_at) - hmToMinutes(s.starts_at)),
    0,
  );

  return (
    <div className="schedule">
      <p className="owner__hint owner__hint--tight">
        График задаёт, на какой точке бариста работает и когда точка открыта
        для гостей. День без смены = точка закрыта.
      </p>
      <div className="schedule__head">
        <button type="button" className="button button--ghost" onClick={() => moveMonth(-1)}>
          ←
        </button>
        <strong>
          {MONTH_NAMES[month.getMonth()]} {month.getFullYear()}
        </strong>
        <button type="button" className="button button--ghost" onClick={() => moveMonth(1)}>
          →
        </button>
        <span className="badge">
          {loading ? "загрузка…" : `часов в месяце: ${Math.round(totalMinutes / 60)}`}
        </span>
      </div>
      <div className="schedule__weekdays">
        {WEEKDAYS.map((d) => (
          <span key={d}>{d}</span>
        ))}
      </div>
      <div className="schedule__grid">
        {cells.map((day, index) => {
          if (!day) return <span key={`empty-${index}`} className="schedule__empty" />;
          const key = ymd(day);
          const count = shifts.filter((s) => s.work_date === key).length;
          return (
            <button
              type="button"
              key={key}
              className={
                "schedule__day" +
                (key === selectedDate ? " is-selected" : "") +
                (key === todayKey ? " is-today" : "")
              }
              onClick={() => setSelectedDate(key)}
            >
              <span>{day.getDate()}</span>
              {count > 0 && <span className="schedule__count">{count}</span>}
            </button>
          );
        })}
      </div>

      {selectedDate ? (
        <div className="schedule__panel">
          <h4>{selectedDate}</h4>
          {dayShifts.length === 0 ? (
            <p className="owner__hint owner__hint--tight">Смен нет — точка закрыта.</p>
          ) : (
            <ul className="schedule__shifts">
              {dayShifts.map((s) => (
                <li key={s.id}>
                  <span>
                    {s.starts_at}–{s.ends_at} · {s.point_title}
                  </span>
                  <button
                    type="button"
                    className="button button--ghost"
                    disabled={busy}
                    onClick={() => void removeShift(s.id)}
                  >
                    Убрать
                  </button>
                </li>
              ))}
            </ul>
          )}
          {points.length === 0 ? (
            <p className="owner__hint">Сначала создайте точку.</p>
          ) : (
            <form className="owner__form owner__form--plain" onSubmit={addShift}>
              <div className="owner__grid">
                <label className="field">
                  <span>Точка</span>
                  <select value={pointId} onChange={(e) => setPointId(e.target.value)}>
                    {points.map((p) => (
                      <option key={p.id} value={p.id}>
                        {p.title}
                      </option>
                    ))}
                  </select>
                </label>
                <label className="field">
                  <span>Начало</span>
                  <input
                    type="time"
                    required
                    value={startsAt}
                    onChange={(e) => setStartsAt(e.target.value)}
                  />
                </label>
                <label className="field">
                  <span>Конец</span>
                  <input
                    type="time"
                    required
                    value={endsAt}
                    onChange={(e) => setEndsAt(e.target.value)}
                  />
                </label>
              </div>
              <button className="button" disabled={busy || !pointId}>
                {busy ? "Сохраняем…" : "Добавить смену"}
              </button>
            </form>
          )}
        </div>
      ) : (
        <p className="owner__hint owner__hint--tight">Выберите день в календаре.</p>
      )}
      {error && <p className="owner__error">{error}</p>}
    </div>
  );
}

function EditBaristaForm({
  barista,
  onSaved,
}: {
  barista: Barista;
  onSaved: () => void | Promise<void>;
}) {
  const [email, setEmail] = useState(barista.email);
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (password !== "" && password.length < 8) {
      setError("Пароль короче 8 символов");
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const body: { email: string; password?: string } = { email: email.trim() };
      if (password !== "") body.password = password;
      await api<Barista>(`/admin/baristas/${barista.id}`, {
        method: "PATCH",
        body,
        token: loadTokens()?.access,
      });
      await onSaved();
    } catch (err) {
      setError(err instanceof Error ? err.message : "ошибка сети");
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="owner__form" onSubmit={submit}>
      <div className="owner__grid">
        <label className="field">
          <span>Email</span>
          <input type="email" required value={email} onChange={(e) => setEmail(e.target.value)} />
        </label>
        <label className="field">
          <span>Новый пароль (мин. 8)</span>
          <input
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            minLength={8}
            placeholder="пусто — не менять"
            autoComplete="new-password"
          />
        </label>
      </div>
      <p className="owner__hint owner__hint--tight">
        Пароль хранится только в виде необратимого хеша и после сохранения не
        показывается. Если бариста забыл пароль — задайте новый: старый перестанет
        действовать, а сессии бариста завершатся.
      </p>
      <p className="owner__hint owner__hint--tight">
        Точки не привязываются к аккаунту — откройте «График» и расставьте смены.
      </p>
      {error && <p className="owner__error">{error}</p>}
      <div className="owner__row">
        <button
          type="button"
          className="button button--ghost"
          onClick={() => setPassword(generatePassword())}
        >
          Сгенерировать пароль
        </button>
        <button className="button" disabled={busy}>
          {busy ? "Сохраняем…" : "Сохранить баристу"}
        </button>
      </div>
    </form>
  );
}

function rubToMinor(value: string): number {
  return Math.round(Number(value.replace(",", ".").trim()) * 100);
}

// Перерывы с пустыми полями не отправляем: бэкенд справедливо сочтёт их ошибкой.
function cleanBreaks(breaks: Break[]): Break[] {
  return breaks.filter((b) => b.start.trim() && b.end.trim());
}

const rubFmt = new Intl.NumberFormat("ru-RU", { maximumFractionDigits: 2 });

function minorToRub(minor: number): string {
  return rubFmt.format(minor / 100);
}

// Часы работы в минутах от полуночи: «8:00» и «08:00» считаются одинаково.
function hmToMinutes(value: string): number {
  const [h, m] = value.split(":");
  return (Number(h) || 0) * 60 + (Number(m) || 0);
}

// Время идёт вперёд: конец раньше начала — смена через полночь, совпадение —
// круглосуточно. Подпись в списке точек должна это показывать, а не молчать.
function workHoursLabel(start: string, end: string): string {
  if (!start || !end) return "часы не заданы";
  if (hmToMinutes(start) === hmToMinutes(end)) return "круглосуточно";
  if (hmToMinutes(end) < hmToMinutes(start)) return `${start}–${end} (через полночь)`;
  return `${start}–${end}`;
}

// Пароль генерируется в браузере владельца и уходит на сервер только в момент
// создания или смены. Сервер хранит лишь необратимый хеш и обратно пароль не
// возвращает; забытый пароль заменяется новым.
function generatePassword(): string {
  const alphabet = "abcdefghjkmnpqrstuvwxyzABCDEFGHJKMNPQRSTUVWXYZ23456789";
  const values = new Uint32Array(12);
  crypto.getRandomValues(values);
  let out = "";
  for (let i = 0; i < values.length; i++) out += alphabet[values[i] % alphabet.length];
  return out;
}

function AddBaristaForm({
  points,
  onCreated,
}: {
  points: Point[];
  onCreated: () => void | Promise<void>;
}) {
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await api<Barista>("/admin/baristas", {
        token: loadTokens()?.access,
        body: { email: email.trim(), password },
      });
      setEmail("");
      setPassword("");
      await onCreated();
    } catch (err) {
      setError(err instanceof Error ? err.message : "ошибка сети");
    } finally {
      setBusy(false);
    }
  }

  if (points.length === 0) {
    return (
      <p className="owner__hint">
        Сначала создайте точку — в графике смен нужно выбрать, где работает бариста.
      </p>
    );
  }
  return (
    <form className="owner__form" onSubmit={submit}>
      <div className="owner__grid">
        <label className="field">
          <span>Email бариста</span>
          <input type="email" required value={email} onChange={(e) => setEmail(e.target.value)} />
        </label>
        <label className="field">
          <span>Пароль (мин. 8)</span>
          <input required minLength={8} value={password} onChange={(e) => setPassword(e.target.value)} />
        </label>
      </div>
      <p className="owner__hint owner__hint--tight">
        Пароль сохраняется только в виде необратимого хеша и после создания не
        показывается. Передайте его баристе сразу; если забудете — задайте новый
        через «Изменить».
      </p>
      <p className="owner__hint owner__hint--tight">
        Точки задаются графиком: создайте аккаунт, затем откройте «График» и
        расставьте смены.
      </p>
      <div className="owner__row">
        <button
          type="button"
          className="button button--ghost"
          onClick={() => setPassword(generatePassword())}
        >
          Сгенерировать пароль
        </button>
        <button className="button" disabled={busy}>
          {busy ? "Создаём…" : "Создать баристу"}
        </button>
      </div>
      {error && <p className="owner__error">{error}</p>}
    </form>
  );
}

/* --------------------------- Общий каркас -------------------------------- */

function OwnerShell({
  title,
  subtitle,
  children,
  onLogout,
}: {
  title: string;
  subtitle: string;
  children: ReactNode;
  onLogout?: () => void;
}) {
  return (
    <>
      <header className="top">
        <div className="top__inner">
          <a className="logo" href={publicHref("/")} aria-label="coffeely">
            <span className="logo__mark" aria-hidden="true" />
            coffeely
          </a>
          <nav className="top__nav">
            {onLogout ? (
              <button type="button" className="top__cta top__cta--button" onClick={onLogout}>
                Выйти
              </button>
            ) : (
              <a className="top__cta" href={publicHref("/")}>
                На витрину
              </a>
            )}
          </nav>
        </div>
      </header>
      <main className="owner">
        <div className="owner__head">
          <h1 className="owner__title">{title}</h1>
          <p className="owner__subtitle">{subtitle}</p>
        </div>
        {children}
      </main>
      <footer className="foot">
        <div className="foot__inner">
          <LegalLinks />
          <span className="foot__muted">
            © {new Date().getFullYear()} Inceptech ·{" "}
            <a href={`mailto:${CONTACT}`}>{CONTACT}</a>
          </span>
        </div>
      </footer>
    </>
  );
}

/* --------------------------- Аналитика владельца ------------------------- */

type OAWindow = { days: number; from: string; to: string };

type OATotals = {
  orders: number;
  given_out: number;
  cancelled: number;
  utilized: number;
  active_orders: number;
  overdue_now: number;
  revenue_minor: number;
  aov_minor: number;
  on_time: number;
  missed: number;
  on_time_pct: number;
  avg_make_seconds: number;
  avg_pickup_delay_seconds: number;
  repeat_clients: number;
  clients_with_orders: number;
  repeat_rate_pct: number;
};

type OADaily = {
  date: string;
  orders: number;
  given_out: number;
  cancelled: number;
  utilized: number;
  revenue_minor: number;
};

type OAPoint = {
  id: string;
  title: string;
  address: string;
  orders: number;
  given_out: number;
  cancelled: number;
  utilized: number;
  revenue_minor: number;
  aov_minor: number;
  on_time: number;
  missed: number;
  on_time_pct: number;
  active_orders: number;
  overdue_now: number;
  on_break: boolean;
  break_seconds_left: number;
};

type OABucket = { key: number; orders: number };
type OATopItem = { title: string; qty: number; revenue_minor: number };
type OACancelReason = { reason: string; count: number };
type OACancellation = {
  id: string;
  number: string;
  point_title: string;
  reason: string;
  total_minor: number;
  created_at: string;
  actor: string;
  actor_role: string;
};
type OABarista = {
  id: string;
  name: string;
  orders: number;
  revenue_minor: number;
  cancelled: number;
};

type OwnerAnalyticsData = {
  window: OAWindow;
  totals: OATotals;
  daily: OADaily[];
  points: OAPoint[];
  hours: OABucket[];
  weekdays: OABucket[];
  top_items: OATopItem[];
  cancel_reasons: OACancelReason[];
  cancellations: OACancellation[];
  baristas: OABarista[];
  points_on_break: number;
};

const oaNum = new Intl.NumberFormat("ru-RU");
const oaMoneyFmt = new Intl.NumberFormat("ru-RU", { maximumFractionDigits: 0 });
function oaMoney(minor: number): string {
  return `${oaMoneyFmt.format(Math.round(minor / 100))} ₽`;
}
function oaPct(v: number): string {
  return `${new Intl.NumberFormat("ru-RU", { maximumFractionDigits: 1 }).format(v)}%`;
}
function oaRole(role: string): string {
  switch (role) {
    case "barista":
      return "бариста";
    case "owner":
      return "владелец";
    case "client":
      return "гость";
    default:
      return role || "неизвестно";
  }
}
function oaDuration(seconds: number): string {
  if (seconds <= 0) return "—";
  if (seconds < 60) return `${Math.round(seconds)} с`;
  if (seconds < 3600) return `${Math.round(seconds / 60)} мин`;
  const h = Math.floor(seconds / 3600);
  const m = Math.round((seconds % 3600) / 60);
  return m > 0 ? `${h} ч ${m} мин` : `${h} ч`;
}

// Столбцы с явной высотой в пикселях, а не в процентах: в кабинете владельца
// процентная высота внутри flex-контейнера схлопывалась, и график выглядел
// пустым. Для длинного окна (90 дней) включаем горизонтальную прокрутку.
type OwnerBarItem = { id: string; value: number; label?: string; title: string };

function OwnerBars({ items }: { items: OwnerBarItem[] }) {
  const max = Math.max(1, ...items.map((i) => i.value));
  const chartHeight = 120;
  const dense = items.length > 40;
  return (
    <div className="admin__chart">
      <div className="admin__bars" style={dense ? { overflowX: "auto" } : undefined}>
        {items.map((it) => (
          <div
            className="admin__bar-wrap"
            key={it.id}
            title={it.title}
            style={dense ? { minWidth: 20 } : undefined}
          >
            {it.value > 0 && (
              <span className="admin__bar-value">{oaNum.format(it.value)}</span>
            )}
            <div
              className={`admin__bar${it.value === 0 ? " admin__bar--zero" : ""}`}
              style={{
                height: `${Math.max(2, Math.round((it.value / max) * chartHeight))}px`,
              }}
            />
            {it.label ? <span className="admin__bar-label">{it.label}</span> : null}
          </div>
        ))}
      </div>
      <p className="admin__chart-readout">
        {items.length === 0
          ? "Нет данных за период"
          : `максимум: ${oaNum.format(max)}`}
      </p>
    </div>
  );
}

function ownerCsv(rows: (string | number)[][]): string {
  return rows
    .map((row) =>
      row
        .map((cell) => {
          const s = String(cell ?? "");
          return /[";\r\n]/.test(s) ? `"${s.replace(/"/g, '""')}"` : s;
        })
        .join(";"),
    )
    .join("\r\n");
}

function ownerDownloadCsv(name: string, rows: (string | number)[][]) {
  const blob = new Blob([`\uFEFF${ownerCsv(rows)}`], { type: "text/csv;charset=utf-8" });
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  document.body.appendChild(a);
  a.click();
  a.remove();
  URL.revokeObjectURL(url);
}

// Отдельная страница владельца: базовая аналитика, которая важна ему самому.
// Это не внутренняя админка создателей и не CRM-биллинг — только свои точки.
function OwnerAnalytics() {
  const [state, setState] = useState<"loading" | "login" | "ready">("loading");
  const [days, setDays] = useState(30);
  const [data, setData] = useState<OwnerAnalyticsData | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [authNotice, setAuthNotice] = useState<string | null>(null);

  useEffect(() => {
    const onExpired = (event: Event) => {
      const detail = (event as CustomEvent<{ message?: string }>).detail;
      setAuthNotice(detail?.message ?? "Сессия истекла — войдите снова.");
      setState("login");
    };
    window.addEventListener("coffeely:session-expired", onExpired);
    return () => window.removeEventListener("coffeely:session-expired", onExpired);
  }, []);

  useEffect(() => {
    void (async () => {
      const t = loadTokens();
      if (!t) {
        setState("login");
        return;
      }
      try {
        const me = await api<User>("/auth/me", { token: t.access });
        if (me.role !== "owner") throw new Error("не владелец");
        setState("ready");
      } catch {
        clearTokens();
        setState("login");
      }
    })();
  }, []);

  useEffect(() => {
    if (state !== "ready") return;
    void (async () => {
      try {
        const t = loadTokens();
        const res = await api<OwnerAnalyticsData>(`/admin/analytics?days=${days}`, {
          token: t?.access,
        });
        setData(res);
        setError(null);
      } catch (e) {
        setError(e instanceof Error ? e.message : "не удалось загрузить аналитику");
      }
    })();
  }, [state, days]);

  if (state === "loading") {
    return (
      <OwnerShell title="Аналитика" subtitle="Загружаем…">
        <p className="owner__hint">…</p>
      </OwnerShell>
    );
  }
  if (state === "login") {
    return <OwnerLogin notice={authNotice} onDone={() => setState("ready")} />;
  }

  const t = data?.totals;
  // Старый backend без рейтинга барист не должен ломать страницу во время
  // последовательного деплоя backend/frontend.
  const baristas = data?.baristas ?? [];
  const cancellations = data?.cancellations ?? [];

  // Отчёты собираются из уже загруженной аналитики: у владельца нет отдельного
  // BI, но выгрузку в Excel он должен получать так же, как внутренняя админка.
  function exportAll() {
    if (!data) return;
    const tot = data.totals;
    const rows: (string | number)[][] = [
      ["coffeely — отчёт владельца"],
      ["Период", `${data.window.from} — ${data.window.to}`, `${data.window.days} дней`],
      [],
      ["Показатель", "Значение"],
      ["Заказы", tot.orders],
      ["Выдано", tot.given_out],
      ["Отменено", tot.cancelled],
      ["Утилизировано", tot.utilized],
      ["Выручка, ₽", Math.round(tot.revenue_minor / 100)],
      ["Средний чек, ₽", Math.round(tot.aov_minor / 100)],
      ["Дедлайн, %", tot.on_time_pct],
      ["Промахи дедлайна", tot.missed],
      ["Повторные гости, %", tot.repeat_rate_pct],
      ["Среднее производство, сек", tot.avg_make_seconds],
      ["Точек на перерыве", data.points_on_break],
      [],
      ["Заказы по дням"],
      ["Дата", "Заказы", "Выдано", "Отменено", "Утилизировано", "Выручка, ₽"],
      ...data.daily.map((d) => [
        d.date, d.orders, d.given_out, d.cancelled, d.utilized,
        Math.round(d.revenue_minor / 100),
      ]),
      [],
      ["Точки"],
      ["Точка", "Адрес", "Заказы", "Выдано", "Отменено", "Утилизировано",
        "Выручка, ₽", "Средний чек, ₽", "Дедлайн, %", "В работе", "Просрочено", "На перерыве"],
      ...data.points.map((p) => [
        p.title, p.address, p.orders, p.given_out, p.cancelled, p.utilized,
        Math.round(p.revenue_minor / 100), Math.round(p.aov_minor / 100),
        p.on_time_pct, p.active_orders, p.overdue_now, p.on_break ? "да" : "нет",
      ]),
      [],
      ["Бариста"],
      ["Бариста", "Выдано заказов", "Выручка, ₽", "Отменено"],
      ...baristas.map((b) => [
        b.name, b.orders, Math.round(b.revenue_minor / 100), b.cancelled,
      ]),
      [],
      ["Топ позиций"],
      ["Позиция", "Штук", "Выручка, ₽"],
      ...data.top_items.map((i) => [i.title, i.qty, Math.round(i.revenue_minor / 100)]),
      [],
      ["Отмены"],
      ["Причины отмен"],
      ["Причина", "Отмен"],
      ...data.cancel_reasons.map((r) => [r.reason, r.count]),
      [],
      ["Все отмены"],
      ["Дата", "№", "Точка", "Причина", "Сумма, ₽", "Кто отменил", "Роль"],
      ...cancellations.map((c) => [
        c.created_at, c.number, c.point_title, c.reason,
        Math.round(c.total_minor / 100), c.actor || "неизвестно", oaRole(c.actor_role),
      ]),
    ];
    ownerDownloadCsv(`coffeely-report-${data.window.to}.csv`, rows);
  }

  return (
    <OwnerShell
      title="Аналитика"
      subtitle={
        data
          ? `${data.window.from} — ${data.window.to} · по вашим точкам`
          : "Загружаем аналитику…"
      }
      onLogout={() => {
        const tk = loadTokens();
        if (tk) void api("/auth/logout", { body: { refresh_token: tk.refresh } });
        clearTokens();
        window.location.href = "/";
      }}
    >
      <section className="owner__block">
        <div className="admin__controls">
          <a className="button button--ghost" href="/owner">
            ← В кабинет
          </a>
          <div className="admin__seg">
            {[7, 30, 90].map((d) => (
              <button
                type="button"
                key={d}
                className={d === days ? "admin__seg-btn admin__seg-btn--on" : "admin__seg-btn"}
                onClick={() => setDays(d)}
              >
                {d} дней
              </button>
            ))}
          </div>
        </div>
        <div className="owner__export">
          <button type="button" className="button" onClick={exportAll} disabled={!data}>
            Скачать отчёт CSV
          </button>
        </div>
        <p className="owner__hint">
          В отчёте: сводка, заказы по дням, точки, бариста, топ позиций и причины отмен.
        </p>
        {error && <p className="owner__error">{error}</p>}
        {!data && <p className="owner__hint">Загружаем аналитику…</p>}
      </section>

      {data && t && (
        <>
          <div className="admin__kpis">
            <div className="admin__kpi">
              <p className="admin__kpi-label">Выручка</p>
              <p className="admin__kpi-value">{oaMoney(t.revenue_minor)}</p>
              <p className="admin__kpi-hint">выдано {oaNum.format(t.given_out)} заказов</p>
            </div>
            <div className="admin__kpi">
              <p className="admin__kpi-label">Заказы</p>
              <p className="admin__kpi-value">{oaNum.format(t.orders)}</p>
              <p className="admin__kpi-hint">сейчас в работе {oaNum.format(t.active_orders)}</p>
            </div>
            <div className="admin__kpi">
              <p className="admin__kpi-label">Средний чек</p>
              <p className="admin__kpi-value">{oaMoney(t.aov_minor)}</p>
              <p className="admin__kpi-hint">по выданным заказам</p>
            </div>
            <div className="admin__kpi">
              <p className="admin__kpi-label">Дедлайн</p>
              <p className="admin__kpi-value">{oaPct(t.on_time_pct)}</p>
              <p className="admin__kpi-hint">
                вовремя {t.on_time} · промах {t.missed}
              </p>
            </div>
            <div className="admin__kpi">
              <p className="admin__kpi-label">Отмены</p>
              <p className="admin__kpi-value">{oaNum.format(t.cancelled)}</p>
              <p className="admin__kpi-hint">утилизировано {t.utilized}</p>
            </div>
            <div className="admin__kpi">
              <p className="admin__kpi-label">Повторные гости</p>
              <p className="admin__kpi-value">{oaPct(t.repeat_rate_pct)}</p>
              <p className="admin__kpi-hint">
                {t.repeat_clients} из {t.clients_with_orders}
              </p>
            </div>
            <div className="admin__kpi">
              <p className="admin__kpi-label">Производство</p>
              <p className="admin__kpi-value">{oaDuration(t.avg_make_seconds)}</p>
              <p className="admin__kpi-hint">в работе → готов</p>
            </div>
            <div className="admin__kpi">
              <p className="admin__kpi-label">Точки на перерыве</p>
              <p className="admin__kpi-value">{oaNum.format(data.points_on_break)}</p>
              <p className="admin__kpi-hint">сейчас закрыты баристой</p>
            </div>
          </div>

          <section className="admin__panel">
            <div className="admin__panel-head">
              <h2 className="admin__panel-title">Заказы по дням</h2>
              <span className="admin__panel-hint">высота — число заказов</span>
            </div>
            <OwnerBars
              items={data.daily.map((d, i) => ({
                id: d.date,
                value: d.orders,
                label:
                  data.daily.length <= 14 ||
                  i % Math.max(1, Math.ceil(data.daily.length / 8)) === 0
                    ? d.date.slice(5)
                    : undefined,
                title: `${d.date}: ${d.orders} заказов, ${oaMoney(d.revenue_minor)}`,
              }))}
            />
          </section>

          <section className="admin__panel">
            <div className="admin__panel-head">
              <h2 className="admin__panel-title">Точки</h2>
              <span className="admin__panel-hint">за период</span>
            </div>
            <div className="admin__scroll">
              <table className="admin__table">
                <thead>
                  <tr>
                    <th>Точка</th>
                    <th className="num">Заказы</th>
                    <th className="num">Выручка</th>
                    <th className="num">Ср. чек</th>
                    <th className="num">Дедлайн</th>
                    <th className="num">Отмены</th>
                    <th className="num">Сейчас</th>
                  </tr>
                </thead>
                <tbody>
                  {data.points.length === 0 && (
                    <tr>
                      <td colSpan={7} className="muted">
                        Точек пока нет.
                      </td>
                    </tr>
                  )}
                  {data.points.map((p) => (
                    <tr key={p.id}>
                      <td>
                        <strong>{p.title}</strong>
                        {p.address ? <span className="admin__sub"> · {p.address}</span> : null}
                        {p.on_break && (
                          <span className="admin__tag admin__tag--off">
                            перерыв · {Math.ceil(p.break_seconds_left / 60)} мин
                          </span>
                        )}
                      </td>
                      <td className="num">{oaNum.format(p.orders)}</td>
                      <td className="num">{oaMoney(p.revenue_minor)}</td>
                      <td className="num">{oaMoney(p.aov_minor)}</td>
                      <td className="num">{oaPct(p.on_time_pct)}</td>
                      <td className="num">
                        {p.cancelled}
                        {p.utilized > 0 && <span className="admin__sub"> · утил. {p.utilized}</span>}
                      </td>
                      <td className="num">
                        {p.active_orders}
                        {p.overdue_now > 0 && (
                          <span className="admin__tag admin__tag--danger">
                            {p.overdue_now} просм.
                          </span>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </section>

          <section className="admin__panel">
            <div className="admin__panel-head">
              <h2 className="admin__panel-title">Бариста</h2>
              <span className="admin__panel-hint">кто сколько выдал за период</span>
            </div>
            <table className="admin__table admin__table--compact">
              <thead>
                <tr>
                  <th>Бариста</th>
                  <th className="num">Выдано</th>
                  <th className="num">Выручка</th>
                  <th className="num">Отменено</th>
                </tr>
              </thead>
              <tbody>
                {baristas.length === 0 && (
                  <tr>
                    <td colSpan={4} className="muted">
                      Бариста пока нет.
                    </td>
                  </tr>
                )}
                {baristas.map((b) => (
                  <tr key={b.id}>
                    <td>{b.name}</td>
                    <td className="num">{oaNum.format(b.orders)}</td>
                    <td className="num">{oaMoney(b.revenue_minor)}</td>
                    <td className="num">{oaNum.format(b.cancelled)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </section>

          <section className="admin__panel">
            <div className="admin__panel-head">
              <h2 className="admin__panel-title">Топ позиций</h2>
              <span className="admin__panel-hint">по выручке</span>
            </div>
            <table className="admin__table admin__table--compact">
              <thead>
                <tr>
                  <th>Позиция</th>
                  <th className="num">Штук</th>
                  <th className="num">Выручка</th>
                </tr>
              </thead>
              <tbody>
                {data.top_items.length === 0 && (
                  <tr>
                    <td colSpan={3} className="muted">
                      Заказов ещё не было.
                    </td>
                  </tr>
                )}
                {data.top_items.map((it) => (
                  <tr key={it.title}>
                    <td>{it.title}</td>
                    <td className="num">{oaNum.format(it.qty)}</td>
                    <td className="num">{oaMoney(it.revenue_minor)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </section>

          <section className="admin__panel">
            <div className="admin__panel-head">
              <h2 className="admin__panel-title">Отмены</h2>
              <span className="admin__panel-hint">причины и кто отменил</span>
            </div>
            {data.cancel_reasons.length > 0 && (
              <div className="admin__tags">
                {data.cancel_reasons.map((r) => (
                  <span className="admin__tag" key={r.reason}>
                    {r.reason} · {r.count}
                  </span>
                ))}
              </div>
            )}
            <div className="admin__scroll">
              <table className="admin__table admin__table--compact">
                <thead>
                  <tr>
                    <th>Дата</th>
                    <th>№</th>
                    <th>Точка</th>
                    <th>Причина</th>
                    <th className="num">Сумма</th>
                    <th>Кто отменил</th>
                  </tr>
                </thead>
                <tbody>
                  {cancellations.length === 0 && (
                    <tr>
                      <td colSpan={6} className="muted">
                        Отмен не было.
                      </td>
                    </tr>
                  )}
                  {cancellations.map((c) => (
                    <tr key={c.id}>
                      <td>{c.created_at}</td>
                      <td>{c.number}</td>
                      <td>{c.point_title}</td>
                      <td>{c.reason}</td>
                      <td className="num">{oaMoney(c.total_minor)}</td>
                      <td>
                        {c.actor || "неизвестно"}
                        <span className="admin__sub"> · {oaRole(c.actor_role)}</span>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </section>

          <section className="admin__panel">
            <div className="admin__panel-head">
              <h2 className="admin__panel-title">Нагрузка по часам</h2>
              <span className="admin__panel-hint">локальное время точек</span>
            </div>
            <OwnerBars
              items={data.hours.map((h) => ({
                id: String(h.key),
                value: h.orders,
                label: h.key % 3 === 0 ? String(h.key) : undefined,
                title: `${h.key}:00 — ${h.orders} заказов`,
              }))}
            />
          </section>
        </>
      )}
    </OwnerShell>
  );
}
