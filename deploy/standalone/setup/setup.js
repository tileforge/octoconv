'use strict';
const el = id => document.getElementById(id);
const panels = ['account', 'workers', 'progress', 'ready'];
const phases = {
  prepare: 'Настройки установки',
  ui: 'Сборка веб-интерфейса',
  images: 'Загрузка и сборка образов',
  services: 'Запуск сервисов',
  workers: 'Подключение выбранных воркеров',
  health: 'Проверка API, PostgreSQL, Redis и хранилища',
  admin: 'Создание администратора',
};
const catalog = [
  ['Архивы', 'Упаковка нескольких файлов в ZIP', 'archive', 'Включено всегда'],
  ['Изображения', 'PNG, JPEG, WebP, HEIC', 'image', 'Конвертация', 'image-render'],
  ['Изображения в PDF', 'PDF из растровых изображений', 'imagepdf', 'Создание PDF'],
  ['Drawing Diff', 'Сравнение чертежей PDF и DXF', 'caddraw-diff', 'Наложение, две ревизии и JSON'],
  ['CAD Drawing', 'Чертежи из STEP, IGES и STL', 'cad-drawing', 'PDF или SVG и отчёт JSON'],
  ['Поиск по форме', 'Поиск копий файлов и похожих деталей STEP и STP', 'cad-fingerprint', 'Включить Search, pgvector и воркер CAD'],
  ['CAD Repair', 'Проверка и исправление сетки STL', 'cad-repair', 'STL и отчёт JSON'],
  ['CAD Diff', 'Сравнение деталей и сборок STEP', 'cad-diff', '3D, PNG и JSON'],
  ['CAD', 'STEP, IGES, STL, DXF, DWG', 'cad', 'Конвертация и превью'],
  ['Документы', 'Word, Excel, PowerPoint', 'document', 'Конвертация', 'document-render'],
  ['Видео', 'Видеофайлы и анимация', 'av', 'Конвертация', 'av-render'],
  ['Шаблоны Word', 'DOCX с данными JSON и изображениями', 'document-template', 'DOCX и PDF'],
  ['Работа с PDF', 'Объединение, разделение и поворот страниц', 'document-pdf', 'Инструменты PDF'],
  ['Раскадровка', 'Выбор кадров из видео и таймкоды', 'av-storyboard', 'Контактный лист'],
  ['Аудио', 'Звуковые файлы', 'audio', 'Конвертация'],
  ['Антивирус', 'ClamAV и обновление сигнатур', 'antivirus', 'Проверка файлов'],
  ['Сжатие изображений', 'Без потерь по умолчанию', 'image-optimize', 'JPEG, PNG и WebP'],
  ['Сжатие аудио и видео', 'Без потерь по умолчанию', 'av-optimize', 'MP4, MOV, MKV, WebM, MP3, M4A и OGG'],
  ['Сжатие PDF', 'Дополнительное сжатие картинок по выбору', 'document-optimize', 'PDF'],
  ['Удаление фона', 'Локальная модель IS-Net для фотографий и товаров', 'image-cutout', 'PNG и WebP'],
  ['Диаграммы', 'Схемы Mermaid, PlantUML и Graphviz', 'diagram', 'SVG и PNG'],
  ['Таблицы', 'Преобразование таблиц с сохранением артикулов', 'tabular', 'CSV, XLSX, JSON, Parquet'],
  ['PDF с поиском', 'Добавление текстового слоя на сканы', 'ocr-searchable', 'PDF и изображения'],
  ['Разбор PDF', 'Текст, таблицы и разметка PDF', 'docparse', 'Markdown и JSON'],
  ['Распознавание текста', 'Сканированные документы', 'ocr', 'OCR', 'ocr-render'],
  ['Веб-страницы', 'Статические файлы HTML', 'html', 'Конвертация', 'html-render'],
  ['Тексты', 'Markdown и другие форматы', 'pandoc', 'Конвертация', 'pandoc-render'],
  ['Вёрстка', 'Документы LaTeX', 'tectonic', 'Сборка', 'tectonic-render'],
  ['Очистка файлов', 'Метаданные и активное содержимое', 'probe', 'Очистка'],
];
const token = location.hash.slice(1) || sessionStorage.getItem('setup');
history.replaceState(null, '', '/');
const inputs = new Map();
function message(value = '') {
  el('alert').textContent = value;
  el('alert').hidden = !value;
}
function screen(id) {
  const step = panels.indexOf(id);
  panels.forEach((name, i) => {
    el(name).hidden = i !== step;
    const item = el('steps').children[i];
    item.className = i < step ? 'past' : i === step ? 'active' : '';
    item.firstChild.textContent = i < step ? '✓' : i + 1;
    if (i === step) item.setAttribute('aria-current', 'step');
    else item.removeAttribute('aria-current');
  });
  el(id).querySelector('h1').focus();
  window.scrollTo(0, 0);
}
function workers(profiles) {
  const selected = profiles ?? ['image', 'image-render'];
  if (profiles) el('hint').textContent = 'Продолжаем начатую установку. Выбор воркеров уже сохранён.';
  el('catalog').replaceChildren();
  for (const [name, description, main, action, preview] of catalog) {
    const article = document.createElement('article');
    article.innerHTML = '<h2></h2><small></small><div class="options"></div>';
    article.querySelector('h2').textContent = name;
    article.querySelector('small').textContent = description;
    const mark = () => article.classList.toggle('selected', !!article.querySelector(':checked'));
    for (const profile of preview ? [main, preview] : [main]) {
      const label = document.createElement('label');
      label.className = 'choice';
      const input = document.createElement('input');
      input.type = 'checkbox';
      input.checked = profile === 'archive' || selected.includes(profile);
      input.disabled = profile === 'archive' || !!profiles;
      const text = profile === main ? action : 'Превью';
      input.setAttribute('aria-label', name + ' · ' + text);
      input.addEventListener('change', mark);
      inputs.set(profile, input);
      label.append(input, text);
      article.querySelector('.options').append(label);
    }
    el('catalog').append(article);
    mark();
  }
}
function checks(phase, failed) {
  const index = Object.keys(phases).indexOf(phase);
  el('progress').querySelector('h1').textContent = failed ? 'Установка приостановлена' : 'Идёт установка';
  el('progress').querySelector('p').hidden = failed;
  el('retry').hidden = !failed;
  const list = el('checks');
  list.replaceChildren();
  Object.values(phases).forEach((title, i) => {
    const item = document.createElement('li');
    item.className = i < index ? 'past' : i === index ? (failed ? 'failed' : 'active') : '';
    const icon = document.createElement('span');
    icon.textContent = i < index ? '✓' : i === index && failed ? '!' : i + 1;
    item.append(icon, title);
    list.append(item);
  });
}
async function request(path, data) {
  const response = await fetch(path, {
    method: 'POST', redirect: 'error', credentials: 'omit', cache: 'no-store',
    headers: {Authorization: 'Bearer ' + token, 'Content-Type': 'application/json'},
    body: data && JSON.stringify(data),
  });
  if (response.status === 409 || response.status === 410) return {refused:response.status};
  if (!response.ok) throw new Error('Setup unavailable');
  return path === '/status' ? response.json() : undefined;
}
let lastPhase;
async function refresh(retries = 3) {
  try {
    if (!token) throw new Error('Missing setup link');
    const state = await request('/status');
    if (state.refused) return message('Ссылка истекла. Перезапустите команду настройки.');
    if (lastPhase !== state.phase) {
      message();
      if (state.phase === 'form') {
        sessionStorage.setItem('setup', token);
        workers(state.profiles);
        screen('account');
      } else if (state.phase === 'done') {
        sessionStorage.removeItem('setup');
        el('open').href = state.address;
        if (state.recovered) {
          el('ready').querySelector('p').textContent = 'Администратор уже был создан. Войдите с первоначальным логином и паролем. Данные этой попытки не применялись.';
        }
        el('first').textContent = state.profiles.includes('image')
          ? 'В разделе «Задачи» загрузите PNG, выберите JPG и нажмите «Создать задачу».'
          : 'В разделе «Задачи» выберите два файла и создайте ZIP-архив.';
        screen('ready');
      } else {
        sessionStorage.setItem('setup', token);
        if (el('progress').hidden) screen('progress');
        const failed = state.phase === 'error';
        checks(failed ? state.failed : state.phase, failed);
        if (failed) {
          workers(state.profiles);
          message('Не удалось завершить этап «' + phases[state.failed] + '». Проверьте сообщение в терминале и повторите настройку.');
        }
      }
      lastPhase = state.phase;
    }
    if (!['form', 'done', 'error'].includes(state.phase)) setTimeout(refresh, 1000);
  } catch {
    if (token && retries > 0) {
      setTimeout(() => refresh(retries - 1), 1500);
      return;
    }
    message('Мастер недоступен. Откройте ссылку из терминала или перезапустите команду настройки.');
  }
}
el('show').onclick = () => {
  const visible = el('password').type === 'password';
  for (const name of ['password', 'confirm']) el(name).type = visible ? 'text' : 'password';
  el('show').textContent = visible ? 'Скрыть' : 'Показать';
  el('show').setAttribute('aria-pressed', String(visible));
};
el('credentials').onsubmit = event => {
  event.preventDefault();
  const login = el('login').value.trim().toLowerCase();
  const password = el('password').value;
  if (!/^[a-z0-9][a-z0-9._-]{2,63}$/.test(login)) {
    message('Проверьте длину логина и допустимые символы.');
    return el('login').focus();
  }
  if (!password.trim() || [...password].length < 15 || new TextEncoder().encode(password).length > 512) {
    message('Используйте пароль длиной от 15 символов и не более 512 байт.');
    return el('password').focus();
  }
  if (password !== el('confirm').value) {
    message('Пароли не совпадают.');
    return el('confirm').focus();
  }
  message();
  el('login').value = login;
  screen('workers');
};
el('back').onclick = () => screen('account');
el('retry').querySelector('button').onclick = () => { message(); screen('account'); };
el('install').onclick = async () => {
  const profiles = [...inputs].filter(([key, input]) => key !== 'archive' && input.checked).map(([key]) => key);
  el('install').disabled = el('back').disabled = true;
  try {
    const result = await request('/install', {login:el('login').value, password:el('password').value, profiles});
    el('password').value = el('confirm').value = '';
    if (el('password').type === 'text') el('show').click();
    if (result?.refused) {
      sessionStorage.removeItem('setup');
      el('workers').hidden = true;
      message(result.refused === 409
        ? 'Настройка уже запущена в другой вкладке. Данные из этой вкладки не применялись.'
        : 'Ссылка истекла. Перезапустите команду настройки.');
      window.scrollTo(0, 0);
      return;
    }
    lastPhase = undefined;
    await refresh();
  } catch {
    message('Не удалось отправить настройки. Проверьте, запущен ли мастер в терминале.');
  } finally {
    el('install').disabled = el('back').disabled = false;
  }
};
refresh();
