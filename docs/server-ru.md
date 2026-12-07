# Imagecaster Server — документация

[English](server-en.md) · [README](../README-ru.md)

Imagecaster Server запускает stable-diffusion.cpp и llama.cpp для приложения Imagecaster на компьютере с видеокартой. Он ставит их в одну папку данных, запускает и перезапускает, проверяет их работу, пропускает все запросы к GPU через одну очередь с бюджетом видеопамяти и сообщает о себе в локальной сети через mDNS.

## Содержание

- [Установка и первый запуск](#установка-и-первый-запуск)
- [Режимы работы](#режимы-работы)
- [Папка данных](#папка-данных)
- [Что устанавливается](#что-устанавливается)
- [Настройка](#настройка)
- [Очередь GPU и сторож портов](#очередь-gpu-и-сторож-портов)
- [API](#api)
- [Компоненты](#компоненты)
- [Ограничения и что не проверено](#ограничения-и-что-не-проверено)

## Установка и первый запуск

Архивы релизов (GitHub Releases, тег `v*`):

| Система | Архив | Внутри |
|--------|---------|--------|
| Windows x64 | `.zip` | `imagecaster-server.exe` (окно установки + трей), `imagecaster-server-console.exe` (терминальный интерфейс) |
| Linux x64 | `.tar.gz` | `imagecaster-server` |
| macOS arm64 (Apple Silicon) | `.tar.gz` | `imagecaster-server`, `Imagecaster Server.command` |

Рядом с каждым архивом лежит файл `.sha256`.

**Windows.** `imagecaster-server.exe` открывает окно установки. Шаги: приветствие (видеокарта по данным `nvidia-smi`), папка данных (со свободным местом), ход установки (stable-diffusion.cpp, llama.cpp, первый запуск), готово (адрес для приложения). Дальше сервер работает со значком в трее. После нажатия **Установить** окно можно закрыть в любой момент: установка продолжится, а трей покажет состояние. При следующих запусках сервер сразу уходит в трей, если всё установлено, или открывает шаг установки, если она не закончена. Второй запуск с той же папкой покажет «уже запущен». Если порт 8080 занят, будет понятная ошибка. Дочерние процессы работают без окон консоли и останавливаются вместе с сервером (через объект задания Windows).

Меню трея: состояние Stable Diffusion и LLM, адрес (по щелчку копируется), открыть Stable Diffusion в браузере (`http://127.0.0.1:7860`), **Панель управления** (запускает `imagecaster-server-console.exe attach` в консоли), журнал (`<data>/logs/server.log` в Блокноте), **Выход** (сначала спросит, если в очереди GPU есть задачи).

**Linux.** `./imagecaster-server` — при первом запуске спросит папку данных (Enter оставляет папку по умолчанию), всё установит и покажет панель.

**macOS.** `Imagecaster Server.command` снимает атрибут карантина с вложенного бинарника и запускает его в Терминале (в первый раз: правый щелчок → Открыть).

Ничего не запускается вместе с системой: нет служб, записей в реестре и агентов запуска.

## Режимы работы

| Режим | Команда | Что это |
|------|---------|------------|
| Окно + трей | `imagecaster-server.exe` (сборка для Windows) | окно установки, затем трей |
| Терминальный интерфейс | `imagecaster-server`, `imagecaster-server-console.exe` | панель: сервисы, состояние, GPU, очередь, журналы |
| Подключение | `imagecaster-server attach [host[:port]]` | панель уже запущенного сервера (по умолчанию `127.0.0.1:8080`) |
| Без интерфейса | `imagecaster-server --headless` | без интерфейса, журнал в stdout (systemd); так же работает, когда stdin не терминал. API доступен сразу, установка идёт в фоне (`/api/server/install/status`) |

Флаги: `--data DIR`, `--config FILE` (по умолчанию `<data>/server-config.yaml`), `--port N`, `--headless`, `--version`. Оконная сборка для Windows не запускает терминальный интерфейс и открывает окно, если не указан `--headless`.

### Клавиши терминального интерфейса

| Экран | Клавиши |
|--------|------|
| Главный | `j`/`k` выбор, `s` запуск/остановка, `r` перезапуск, `l` журнал сервиса, `g` очередь GPU, `t` журнал сервера, `q` выход (при подключении — отключиться) |
| Журналы / журнал сервера | `j`/`k`, `pgup`/`pgdn`, `g`/`G` прокрутка, `q`/`esc` назад |
| Очередь GPU | `j`/`k` выбор, `u`/`d` приоритет, `x` отменить/освободить, `q`/`esc` назад |

### Подключение

Подключает панель к работающему серверу через его REST API, например с настольного компьютера к компьютеру с GPU. Опрашивает сервер раз в 3 с. Если связь пропала, на экране остаётся последнее состояние и плашка о переподключении (интервал растёт до 30 с). `q` закрывает только клиент.

### Язык

Английский или русский. Порядок выбора: `IMAGECASTER_LANG=ru|en` → `lang:` в конфиге → в Windows язык интерфейса пользователя (`GetUserDefaultUILanguage`) → `LC_ALL`/`LC_MESSAGES`/`LANG` → английский.

## Папка данных

Всё лежит в одной папке:

```
<data>/
  server-config.yaml
  engines/sd-cpp-<ОС>/        stable-diffusion.cpp (sd-server) и библиотеки CUDA (суффикс платформы: sd-cpp-windows, sd-cpp-linux)
  engines/onnxruntime/       ONNX Runtime для распознавания позы
  models/checkpoints/        модели из одного файла
  models/text_encoders/      текстовые энкодеры и токенизаторы
  models/vae/, models/loras/, models/upscalers/
  models/openpose/           yolox_l.onnx, dw-ll_ucoco_384.onnx
  engines/llama-cpp-<ОС>/   llama.cpp (llama-server) для текстовых моделей (суффикс платформы, как у sd-cpp)
  llamacpp-models.ini        список моделей для llama-server, сервер пишет его по models/ollama
  models/ollama/             текстовые модели в раскладке Ollama (manifests + blobs), их берёт llama.cpp (`llm.models_dir`)
  logs/server.log            server log (Windows window build)
  logs/<service>.log         вывод сервиса; на 20 МБ переносится в .1 (хранится одна старая копия)
  imagecaster-server.lock    one server per folder (Windows window build)
```

Какая папка: `--data` → папка, выбранная при первом запуске (запоминается в `<user config dir>/imagecaster-server/data-dir`) → `~/imagecaster-server` → существующая `~/sd-studio-server` (старое название). `SD_DATA_DIR` важнее значения из конфига.

## Что устанавливается

**stable-diffusion.cpp** (`sdcpp`, по умолчанию). Сервер скачивает готовую сборку `sd-server` версии `master-1186-90cab30` под систему и видеокарту и проверяет sha256 каждого файла:

| Система | Видеокарта NVIDIA (`nvidia-smi -L`) | Другая видеокарта с Vulkan | Без видеокарты |
|---|---|---|---|
| Windows x64 | сборка CUDA 12 upstream + библиотеки CUDA (~0,9 ГБ) | сборка Vulkan upstream (есть `System32\vulkan-1.dll`) | сборка для процессора upstream |
| Linux x64 | своя сборка CUDA 12.8 (`sdcpp-linux-x86_64-cuda.tar.gz` из релиза `sdcpp-90cab30` этого репозитория) | своя сборка Vulkan (есть `/dev/dri/renderD*` и `libvulkan.so.1`) | своя сборка для процессора |
| macOS arm64 | сборка upstream (Metal) | | |

Свои Linux-сборки нужны потому, что сборки upstream требуют glibc 2.43 (Ubuntu 26.04) и не запускаются на Debian 13 и Ubuntu 24.04. Их собирает `.github/workflows/sdcpp.yml` (`tools/sdcpp-build.sh`, Ubuntu 22.04, glibc 2.35). Сам сервер выпускается только для этих трёх платформ (Windows x64, Linux x64, macOS arm64): для Linux arm64, macOS Intel и Windows arm64 сборки sd.cpp нет.

Вместе с движком ставятся ONNX Runtime 1.31.1 (в `engines/onnxruntime`) и модели DWPose с Hugging Face (`yzd-v/DWPose`, в `pose_models_dir`). Обрыв загрузки докачивается с того же места, уже лежащий файл с верной контрольной суммой не скачивается. Готовая установка отмечается файлом `engines/sd-cpp-<ОС>/.installed` с версией. Версия движка задаётся сервером, а не конфигом: новая версия сервера с новой версией sd.cpp ставит движок заново поверх (значение `install.version` в конфиге при загрузке заменяется). Модели картинок установщик не качает — их скачивает Imagecaster. Каталоги движков sd.cpp и llama.cpp получают суффикс платформы (`sd-cpp-windows`, `llama-cpp-linux`, …): папка данных может быть общим томом у Windows и Linux, а сборки движков несовместимы между ОС — каждая держит свою. Старый каталог без суффикса при первом запуске переносится на новое имя, если в нём лежит бинарник текущей ОС (чужая сборка остаётся на месте), пути в старых конфигах обновляются автоматически.

**llama.cpp** (`active_llm: llamacpp` — другого движка текста нет). Сервер скачивает готовую сборку `llama-server` версии `b12283` в `engines/llama-cpp-<ОС>` и проверяет sha256:

| Система | NVIDIA | Vulkan | Без видеокарты |
|---|---|---|---|
| Windows x64 | `win-cuda-12.4` (библиотеки CUDA берутся из `engines/sd-cpp-<ОС>`, если их там нет — качается `cudart-llama-bin-win-cuda-12.4`, 391 МБ) | `win-vulkan` | `win-cpu` |
| Linux x64 | `ubuntu-cuda-12.8` (библиотеки CUDA — из `engines/sd-cpp-<ОС>`, иначе `cudart-…-ubuntu-cuda-12.8`, 594 МБ) | `ubuntu-vulkan` | `ubuntu-x64` |
| macOS | `macos-arm64` (Metal) | | |

Сборки Linux требуют `libssl.so.3` в системе. `llama-server` работает в режиме нескольких моделей (router) на `127.0.0.1:11435`, а сервер сам отвечает на порту `11434` и на `/api/llm/` как Ollama (см. «API»). Модели берутся из `models/ollama` в формате Ollama как есть, без копирования: блоб модели и, у моделей с картинками, отдельный блоб projector. Модели, которые Ollama собрала в свой формат (например `qwen2.5vl:7b`, один блоб без projector), llama.cpp не открывает — запрос к ним и `/api/pull` отвечают понятной ошибкой; берите GGUF с hf.co (`hf.co/<user>/<repo>:<квант>`).

**Программа Ollama** не ставится и не запускается: текстовые модели работают только на llama.cpp. Для Linux ARM, Windows ARM и Mac на Intel сборки llama.cpp нет, поэтому там текстовых моделей нет: процесс `llm` не запускается, в `GET /` нет признака `llamacpp`, маршруты LLM отвечают 503. Папку `<data>/ollama`, куда Ollama ставили прежние версии, можно удалить; скачанные модели лежат отдельно, в `models/ollama`, их не трогайте.

**Модели установленной Ollama** используются без перекачки, только на чтение: сервер дополнительно читает папку `OLLAMA_MODELS` из своего окружения, иначе `~/.ollama/models` (Windows: `%USERPROFILE%\.ollama\models`), а на Linux ещё `/usr/share/ollama/.ollama/models`. Подключённые папки пишутся в лог. Если модель есть в обоих местах, берётся своя. Удалить такую модель через сервер нельзя (409 с подсказкой `ollama rm`); `pull` всегда качает в свою папку. Модели, которые llama.cpp не открывает, в списках не показываются (свои — показываются в `/api/server/models/llm` с `unsupported`, чтобы их можно было удалить). Сервер, запущенный службой под другим пользователем, видит домашнюю папку этого пользователя. Выключить: `llm.read_ollama_models: false`.

**Переход со старой версии.** Конфиг без поля `active_llm` (записан версией до llama.cpp) при первом запуске новой версии переводится на новые движки: `active_sd: sdcpp` и `active_llm: llamacpp`. Прежний конфиг сохраняется рядом как `server-config.yaml.bak-before-sdcpp` (уже существующая копия не перезаписывается), комментарии в конфиге остаются. llama.cpp берёт хранилище моделей Ollama (`models/ollama`, или папка из `OLLAMA_MODELS` старого процесса `ollama`). Если конфиг нельзя записать, переход действует только на этот запуск, причина пишется в журнал.

**Forge и Forge Neo больше не поддерживаются.** При загрузке бэкенды, которые не sd.cpp (`forge`, `forge-neo` и другие свои без `kind: sdcpp`), удаляются из конфига, а `active_sd`, указывающий на удалённый или неизвестный бэкенд, становится `sdcpp`; в журнал пишется одна строка. Если в файле нет секции `sdcpp`, sd.cpp берёт папки моделей удалённого бэкенда (сначала активного, затем `sd-webui-forge-neo/models`) как есть — `Stable-diffusion`, `Lora`, `VAE`, `text_encoder`, `ControlNetPreprocessor/openpose`, `ESRGAN` — и записывает их в новую секцию `sdcpp`, ничего не копируя. Существующая секция `sdcpp` со своими путями не трогается. Запись процесса `python` удаляется, а процесс `sd`, в котором остались данные запуска Forge (бинарник python, `launch.py`, переменные окружения Forge, проверка `/sdapi/v1/options`, установка `zip`), переписывается по активному бэкенду sd.cpp (бинарник, рабочая папка, аргументы, проверка `/sdcpp/v1/capabilities`); прочие переменные окружения, порты и записи `ollama`/`llm` остаются. Если нашлись только эти остатки (бэкенды уже удалены), прежний конфиг сохраняется как `server-config.yaml.bak-before-forge-cleanup`. Конфиг переписывается один раз, прежний сохраняется как `server-config.yaml.bak-before-forge-removal` (уже существующая копия не перезаписывается); если файл нельзя записать, изменение действует только на этот запуск. Папки Forge (`sd-webui-forge-neo`, `python`, `bin/uv`, `uv-cache`) не удаляются: когда модели оттуда больше не нужны, удалите их вручную.

**Старый процесс `ollama`** в конфиге подхватывается при запуске, файл не переписывается: его `OLLAMA_MODELS` становится `llm.models_dir`, `OLLAMA_KEEP_ALIVE` — `llm.keep_alive` (значения из `llm:` главнее), сам процесс отбрасывается, `active_llm: ollama` читается как `llamacpp`.

Старые конфиги: старая запись процесса `python` удаляется.

## Настройка

`<data>/server-config.yaml`. Если поле не указано, остаётся значение по умолчанию. Запись в словаре (`processes.sd`, `backends.sdcpp`), указанная в файле, заменяет запись по умолчанию целиком.

```yaml
port: 8080
mdns: true
lang: ""                      # "", "ru" или "en"
data_dir: /home/user/imagecaster-server
active_sd: sdcpp
active_llm: llamacpp          # всегда llamacpp
llm:
  context_size: 8192          # контекст каждой модели (-c), один на все запросы; options.num_ctx из запроса не учитывается
  models_max: 1               # сколько моделей держать загруженными одновременно
  models_dir: models/ollama   # папка текстовых моделей (раскладка Ollama); по умолчанию <data_dir>/models/ollama
  keep_alive: 24h             # сколько модель держится загруженной без keep_alive в запросе; на картах меньше 24 ГБ — 5m
  read_ollama_models: true    # также брать модели установленной Ollama, только на чтение

gpu:
  total_budget_mb: 0          # 0 = найденная видеопамять - reserve_mb; <= 0 выключает очередь
  reserve_mb: 500
  max_wait_seconds: 120       # ждать бюджет, затем 503 + Retry-After
  lease_ttl_seconds: 90
  sd_default_weight_mb: 11000 # вес задачи SD, когда чекпоинт неизвестен
  sd_overhead_mb: 4500        # вес SD = размер файла чекпоинта + это
  llm_weight_mb: 11000
  guard_ports: true           # сторож портов, см. ниже

processes:
  sd:
    name: Stable Diffusion
    health_url: http://localhost:7860/sdcpp/v1/capabilities
    target_url: http://localhost:7860
    proxy_path: /api/sd/
    internal_port: 7861
    autostart: true
    restart: true
    max_restart: 5
  llm:                        # llama-server
    name: llama.cpp
    binary: engines/llama-cpp-linux/llama-server
    health_url: http://localhost:11434/health
    target_url: http://localhost:11434
    proxy_path: /api/llm/
    internal_port: 11435
    autostart: true
    restart: true
    max_restart: 5
    install: {method: release, target: engines/llama-cpp-linux, version: b12283}

backends:
  sdcpp:
    name: stable-diffusion.cpp
    kind: sdcpp
    process_key: sd
    binary: engines/sd-cpp-linux/sd-server        # Windows: sd-cpp-windows/sd-server.exe
    workdir: engines/sd-cpp-linux
    models_dir: models/checkpoints
    lora_dir: models/loras
    vae_dir: models/vae
    text_encoder_dir: models/text_encoders
    tokenizer_dir: models/text_encoders
    upscaler_dir: models/upscalers
    pose_models_dir: models/openpose
    onnxruntime_lib: engines/onnxruntime/lib/libonnxruntime.so.1.31.1
    install: {method: release, target: engines/sd-cpp-linux}
```

Относительные пути считаются от папки данных.

**Поля процесса**: `name`, `binary`, `args`, `env`, `workdir`, `health_url`, `target_url`, `proxy_path`, `internal_port` (локальный порт за сторожем портов; по умолчанию публичный + 1), `autostart`, `restart`, `max_restart`, `install`, `category` (`utility` — показывается отдельным блоком на панели).

**Поля бэкенда**: `name`, `process_key` (какой процесс его запускает), `binary`, `args`, `workdir`, `models_dir`, `lora_dir`, `vae_dir`, `install` (`method: release`, `target`; версию задаёт сервер).

**Бэкенд stable-diffusion.cpp** (`kind: sdcpp`). Сервер запускает `sd-server` и отвечает на `/api/sd/` своим API заданий (см. «API заданий SD» ниже). Здоровье `sd-server` проверяется по `GET /sdcpp/v1/capabilities`; старый `health_url` в стиле Forge (`/sdapi/v1/options`) при запуске переключается на него. Дополнительные поля:
- `text_encoder_dir`, `upscaler_dir`, `tokenizer_dir` — папки моделей;
- `aliases` — имя модели и файлы, из которых она собирается;
- модель из нескольких файлов собирается и без псевдонима: если в `model.modules` задания пришёл энкодер текста, запускается `--diffusion-model <модель> --llm <энкодер> --vae <VAE>`, файл `.json` среди модулей уходит в `--tokenizer`; энкодеры `clip_l`/`t5xxl` без `--llm` — `--diffusion-model <модель> [--clip_l …] [--t5xxl …] --vae <VAE>`, а для модели с `chroma` в имени ещё `--model-args chroma_use_dit_mask=false`; файл `mmproj` уходит в `--llm_vision`; только VAE — `--model <модель> --vae <VAE>`. Z-Image без модулей отклоняется: sd.cpp не грузит файл «всё в одном». Имена без пути ищутся в `vae_dir`, `text_encoder_dir`, затем `tokenizer_dir`;
- `pose_models_dir` — папка с `yolox_l.onnx` и `dw-ll_ucoco_384.onnx` для `/controlnet/detect` (`dw_openpose_full`). По умолчанию `<models_dir>/../ControlNetPreprocessor/openpose`;
- `onnxruntime_lib` — путь к библиотеке ONNX Runtime. Если не указан, библиотека ищется рядом с исполняемым файлом сервера (и в папке `onnxruntime/` рядом с ним), а в Linux ещё и системным загрузчиком. Если библиотеки или моделей нет, `/controlnet/detect` отвечает 503, остальной сервер работает.

**Обучение LoRA на людей** (`train:`). Включается, только если существуют оба пути и работает очередь GPU; тогда в `features` корня появляется `lora_train`.
```yaml
train:
  python: /home/user/lora-lab/venv/bin/python      # Python из venv ai-toolkit
  toolkit_dir: /home/user/lora-lab/ai-toolkit      # папка с run.py
  steps: 2000                                      # 0 = 2000
```

Переопределение через переменные окружения: `SD_PORT`, `SD_DATA_DIR`, `SD_ACTIVE_BACKEND`.

## Очередь GPU и сторож портов

### Очередь

`gpuqueue` выполняет тяжёлые для GPU запросы, только пока в бюджете видеопамяти есть для них место. Остальные ждут в очереди по порядку (FIFO) с ручным приоритетом. Так движок картинок и движок текстовых моделей не загружают модели одновременно и не исчерпывают видеопамять.

| Путь | Метод | Вес |
|------|--------|--------|
| задание SD (`POST /api/sd/jobs`) | — | размер файла чекпоинта из `model.checkpoint` самого задания (пусто — чекпоинта, выбранного при постановке, см. ниже) + `sd_overhead_mb` (неизвестен или ничего не загружено — `sd_default_weight_mb`), не больше бюджета. Аренду берёт исполнитель заданий — один раз на задание, а не на HTTP-запрос; задание ждёт в очереди сколько нужно (без `max_wait_seconds`). Аренду держит только одно задание SD, следующие ждут в очереди (видны в `/api/gpu/status`) и не забирают бюджет у текстовых моделей |
| `/api/llm/api/generate`, `api/chat`, `api/embed`, `api/embeddings`, `v1/chat/completions`, `v1/completions`, `v1/embeddings` | POST | `llm_weight_mb` |
| всё остальное, включая весь `/api/sd/*` | * | 0 — проходит свободно |

- У аренд есть срок жизни (TTL), он продлевается, пока идёт запрос. Аренда упавшего клиента освобождается сама.
- Ожидание дольше `max_wait_seconds` → `503` с `Retry-After` (только для HTTP-запросов; задания SD ждут без ограничения).
- В очереди уже ждут 100 запросов (ИИ и аренды `/api/gpu/lease`; задания SD не считаются) → `503 gpu queue full` с `Retry-After`; мимо очереди запрос не идёт.
- Задание SD видно в `/api/gpu/status` и на панели, пока ждёт и выполняется (вид `sd`, клиент из задания), двигается через `PATCH /api/gpu/queue/{id}`; отмена его аренды там завершает задание со статусом `cancelled`.
- Состояние хранится в памяти. После перезапуска сервера очередь пустая.
- Управление — на панели (`g`), локально и при подключении.
- С llama.cpp перед заданием SD сервер выгружает простаивающие текстовые модели, если SD и LLM вместе не помещаются в бюджет (`sd + llm_weight_mb > бюджета` или бюджет неизвестен). Модель, которая сейчас отвечает на запрос, не выгружается. Снова она загрузится сама при следующем запросе (1,5–3 с).

### Сторож портов

При `gpu.guard_ports: true` (по умолчанию) сервер сам слушает публичный порт SD `7860` и порт LLM с API Ollama `11434`, а запускаемые им сервисы переносит на `127.0.0.1:7861` / `127.0.0.1:11435`. Любая программа в локальной сети, которая обращается к этим портам напрямую, проходит через ту же очередь, что и `/api/sd/` и `/api/llm/`.

- Сторож работает только для сервисов с `autostart` и локальным `target_url`.
- Занятый публичный порт (например, Ollama, уже запущенная в системе) не трогается. В статусе очереди появляется предупреждение, а этот сервис используется как есть.
- Для sd-server сервер заменяет `--listen-ip/--listen-port` на `--listen-ip 127.0.0.1 --listen-port <internal>`, для llama-server — `--host 127.0.0.1 --port <internal>`.

### Lease API (внешние потребители GPU)

```
POST   /api/gpu/lease                 {kind: sd|llm, client, weight_mb, priority?, wait_seconds?}
       -> 200 {id, acquired: true, ttl_seconds}
       -> 202 {id, acquired: false, position}
       -> 503 {"error": "gpu queue timeout"} + Retry-After
       -> 503 {"error": "gpu queue full"}          (100 waiting)
GET    /api/gpu/lease/{id}            -> {status: active|queued|unknown, position, lease_deadline}
POST   /api/gpu/lease/{id}/heartbeat  -> 200 | 404
DELETE /api/gpu/lease/{id}            -> 200 | 404
PATCH  /api/gpu/queue/{id}            {"move": "up"|"down"} -> 200 {position} | 400 | 404
GET    /api/gpu/status                -> {enabled, budget, running[], queue[], warnings[]}
```

Тело запроса — не больше 1 МБ. `client` обрезается до 32 символов. `wait_seconds` не может быть больше `max_wait_seconds`.

## API

Всё по адресу `http://<host>:8080`. Авторизации нет — сервер рассчитан только на доверенную локальную сеть.

| Эндпоинт | Метод | Что делает |
|----------|--------|--------------|
| `/` | GET | `{name, version, status, features}`; `features` — активные движки и возможности: `sdcpp` (активен бэкенд sd.cpp), `sd_jobs` (API заданий SD ниже), `sd_cache` (задания принимают `cache_mode`), `llamacpp` (если текстовые модели доступны), `lora_train` (установлено обучение LoRA, см. ниже), `face_swap` (есть ONNX Runtime и все шесть моделей лица, см. ниже), `person_without_lora` (человек может быть без LoRA — только с лицом для подмены: `POST /api/train/people`, у такого человека `lora` пуста), `download_stream`. Старые версии сервера поля не отдают |
| `/api/server/status` | GET | `processes`, `health`, `gpu`, `installs`, `models`, процессор и память компьютера `sys` |
| `/api/server/start/{name}` | POST | запустить процесс |
| `/api/server/stop/{name}` | POST | остановить процесс |
| `/api/server/restart/{name}` | POST | перезапустить процесс |
| `/api/server/logs/{name}` | GET | журнал процесса, `?lines=100` |
| `/api/server/install/status` | GET | состояние установки всех компонентов |
| `/api/server/install/status/{key}` | GET | состояние установки одного компонента |
| `/api/server/install/{key}` | POST | установить компонент |
| `/api/server/install/logs/{key}` | GET | журнал установки |
| `/api/server/backends/active` | GET | активный бэкенд `{key, name, process}` |
| `/api/server/models/sd` | GET / POST | список чекпоинтов / скачать `{url, filename}` |
| `/api/server/models/lora` | GET / POST | то же для LoRA |
| `/api/server/models/vae` | GET / POST | то же для VAE |
| `/api/server/models/text_encoder` | GET / POST | то же для энкодеров текста и токенизаторов (`.json`); без `text_encoder_dir` — папка `text_encoder` рядом с `models_dir` |
| `/api/server/models/train` | GET / POST | то же для файлов, нужных только обучению LoRA: папка `train` рядом с `models_dir` |
| `/api/server/models/face` | GET / POST | модели подмены лица (только `.onnx`): папка `face` рядом с `models_dir` |
| `/api/server/models/llm` | GET / POST | список текстовых моделей / скачать модель (тем же кодом, что `/api/pull`; без llama.cpp — 503) |
| `/api/server/models/llm/pull` | GET | скачать текстовую модель с ходом загрузки в потоке, `?name=` |
| `/api/server/models/download/stream` | GET | скачать модель с ходом загрузки в потоке, `?type=sd\|lora\|vae\|text_encoder\|train\|face&url=&filename=` |
| `/api/server/models/delete/{sd,lora,vae,text_encoder,llm}/{name}` | DELETE | удалить модель |
| `/api/gpu/*` | | очередь и аренды, см. выше |
| `/api/sd/*` | * | API заданий SD ниже |
| `/api/llm/*` | * | API, совместимый с Ollama (через очередь): отвечает сам сервер поверх llama.cpp; без llama.cpp — 503 |

**Ollama API поверх llama.cpp** (`/api/llm/…` и порт `11434`): `GET /api/tags`, `GET /api/ps`, `POST /api/show`, `GET /api/version`, `POST /api/chat` и `POST /api/generate` (поток NDJSON по умолчанию, `stream:false` — один ответ; `images` уходят в llama-server как картинки; пустой `prompt`/`messages` загружает модель, а с `keep_alive: 0` выгружает), `POST /api/pull` (из `registry.ollama.ai` и `hf.co`, докачка, проверка sha256), `DELETE /api/delete`, а также `GET /v1/models`, `POST /v1/chat/completions` и `/v1/completions` с именами моделей в формате Ollama. `keep_alive` в запросе понимается как у Ollama (секунды, `"10m"`, `-1` — не выгружать, `0` — выгрузить сразу после ответа; если модель сейчас отвечает на другой запрос — сразу после него). Без `keep_alive` в запросе действует `llm.keep_alive` (по умолчанию 24h), а на картах меньше 24 ГБ — 5 минут. Размер контекста — `llm.context_size` (8192) для всех запросов: `options.num_ctx` не учитывается, и запрос длиннее контекста llama-server отклонит с ошибкой (у Ollama такой запрос с большим `num_ctx` проходит). llama-server всегда слушает `127.0.0.1:11435`; если порт `11434` занят (например, Ollama уже работает в системе как служба), сервер его не трогает, а Ollama API доступен через `http://<host>:8080/api/llm/`. Системный промпт и параметры из модели Ollama (`system`, `params`) подставляются, если их нет в запросе; шаблон Ollama не используется — llama.cpp берёт шаблон из самого GGUF.

### API заданий SD (sd.cpp)

Генерация — задание с номером: сервер отвечает сразу и выполняет задание в фоне. Обрыв соединения клиента задание не отменяет — только явная отмена. Каждое задание несёт свою модель, поэтому два задания с разными моделями подряд выполняются каждое своей (движок перезапускается, только если файлы модели отличаются). Имена — как в sd.cpp: сэмплеры `euler_a`, планировщики `karras` (`""` — по умолчанию), апскейлеры — имя файла модели без расширения, встроенные `lanczos` и `nearest`; для hires `""` означает латентный. Имена Forge (`Euler a`, `Karras`, `R-ESRGAN 4x+`) отклоняются с `invalid_params`. Апскейл модельным апскейлером (`kind: upscale` с моделью) выполняется на sd.cpp как DGL-скрипт с картинкой в именованном входе — upstream убрал отдельный роут `POST /sdcpp/v1/upscale` вместе с роутом выгрузки (#2404); sd.cpp старее #2508 (без именованных входов DGL) отвечает `sd_failed`, движок нужно обновить

Ошибки: `4xx/5xx {"error":{"code","message"}}`, коды `invalid_params`, `model_not_found`, `queue_full`, `not_found`, `not_ready`, `sd_failed`, `cancelled`, `server_restarted`.

```
POST   /api/sd/jobs            {kind: txt2img|img2img|upscale|face_swap, client, client_ref?,
                                model: {checkpoint, vae, modules[], klein_reference, moss_reference},
                                params: {prompt, negative_prompt, sampler, scheduler, steps, cfg_scale,
                                         distilled_cfg_scale, width, height, seed (-1 случайный), clip_skip, batch_size,
                                         hires: {enable, scale, upscaler, denoising, steps, resize_x, resize_y},
                                         cache_mode?, cache_option?,               (кэш шагов sd.cpp, см. ниже)
                                         init_image, mask, denoising_strength,      (img2img)
                                         ref_image?,                                (img2img с klein_reference: вторая картинка-образец, например вещь для примерки)
                                         image, upscaler, scale,                    (upscale; модель не нужна)
                                         image, person, restore_blend?}}            (face_swap; модель не нужна)
       -> 202 JobStatus | 200 JobStatus (тот же client + client_ref уже в очереди, идёт или готов)
       -> 400 invalid_params | model_not_found;  409 model_not_found (пустой checkpoint, ничего не загружено и не в очереди);  429 queue_full (100 незавершённых заданий; задания SD не входят в лимит длины очереди видеокарты, поэтому очередь, полная текстовых запросов, их не отклоняет)
GET    /api/sd/jobs[?client=X]  -> {jobs: [JobStatus]}  (незавершённые и недавние)
GET    /api/sd/jobs/{id}        -> JobStatus | 404
GET    /api/sd/jobs/{id}/result -> {images: [base64 png], info} | 409 not_ready | 404
POST   /api/sd/jobs/{id}/cancel -> JobStatus (задание из очереди возвращается уже отменённым; идущее останавливается вскоре; повтор безвреден; завершённое задание не меняется)
DELETE /api/sd/jobs/{id}        -> 204 | 404  (результат забран; незавершённое задание отменяется)
GET    /api/sd/checkpoints      -> {checkpoints: [{name, file}]}   (name — как в model.checkpoint)
GET    /api/sd/vaes             -> {vaes: [{name, file}]}
GET    /api/sd/loras            -> {loras: [{name, path}]}         (в промпте: <lora:name:вес>)
GET    /api/sd/samplers         -> {samplers: [...]}
GET    /api/sd/schedulers       -> {schedulers: ["", ...]}
GET    /api/sd/upscalers        -> {upscalers: [{name, scale}]}
GET    /api/sd/memory           -> {ram, cuda}
GET    /api/sd/state            -> {loaded_checkpoint, running_job}
POST   /api/sd/unload           -> {} | 409, пока идёт задание
POST   /api/sd/controlnet/detect   поиск позы (dw_openpose_full)

JobStatus = {id, kind, client, client_ref, status: queued|running|completed|failed|cancelled|lost,
             position (0, если не queued), progress: {step, steps}, error: null|{code, message},
             created_at, started_at, finished_at, expires_at}   (RFC3339, null — если не задано)
```

- `model.checkpoint: ""` — определяется при постановке: модель последнего незавершённого задания в очереди, а если очередь пуста — загруженная, с её VAE и модулями, если задание не задаёт свои; ни того ни другого — `409 model_not_found`. Аренда видеокарты и статус задания дальше идут с этим чекпоинтом.
- `info` результата txt2img/img2img: `checkpoint` (итоговый), `vae`, `modules`, `sampler`, `scheduler`, `steps`, `cfg_scale` (фактические, с подставленными 20 и 7 по умолчанию), `seed` (фактический), `all_seeds`, `width`, `height`, `prompt`, `negative_prompt`, `batch_size`, `denoising_strength` (только img2img), `sd_model_name`, `backend`.
- `cache_mode` — кэш шагов sd.cpp: `easycache`, `dbcache`, `taylorseer`, `cache-dit` (трансформерные модели: Flux, Chroma, Moss, Z-Image), `ucache` (U-Net: SD 1.5, SDXL), `spectrum` (оба вида). Пропускает почти одинаковые вычисления соседних шагов: быстрее примерно в 2 раза ценой мелких деталей; на моделях с 4–8 шагами почти бесполезен. `cache_option` — параметры sd.cpp `ключ=число[,ключ=число…]` (например `threshold=0.2,start=0.15`). Без `cache_mode` кэш выключен, `cache_option` без режима — `400`. Режим и параметры попадают в `info` результата. Сервер с этой возможностью сообщает `sd_cache` в `features` корня `/`.
- `face_swap` вставляет лицо обученного человека (`person` — имя из `/api/train/people` с `identity: true`) в `image`: находится самое крупное лицо (SCRFD), подменяется (inswapper 128), восстанавливается (GFPGAN 1.4, доля `restore_blend`, 0..1, по умолчанию 0.6) и вклеивается только в области лица (BiSeNet) — волосы и фон не меняются. Работает на процессоре (ONNX Runtime, около 1.3 с на кадр на 6 ядрах), очередь GPU не ждёт, задания идут по одному. Кадр без лица, с лицом ниже 60 px или повёрнутым больше чем на 65° не меняется: `images: []`. `info` результата: `face_swap: done|skipped`, `skip: ""|no_face|face_small|yaw`, `face_px`, `yaw`. Ошибки при отправке: `400 invalid_params` (нет image/person, `restore_blend` вне 0..1), `404 person_not_found`, `409 identity_missing` (у человека ещё нет отпечатка лица), `503 face_models_missing`. Модели в `<face>` (папка `face` рядом с `models_dir`): `det_10g.onnx`, `1k3d68.onnx`, `w600k_r50.onnx` (insightface buffalo_l), `inswapper_128.onnx` (fp32), `bisenet_resnet_34.onnx`, `gfpgan_1.4.onnx`.
- `running` начинается, когда движок сообщает первый шаг (загрузка модели считается `queued`).
- Результаты хранятся на диске в `<data>/sdjobs` `sd.job_result_ttl_hours` часов (по умолчанию 24) и переживают перезапуск; задания, которые при перезапуске стояли в очереди или шли, становятся `lost` с `server_restarted`. Просроченные результаты удаляются. Папка и файлы доступны только пользователю сервера (0700/0600); входные картинки задания после его окончания в памяти не хранятся.
- `/api/sd/*` и `/api/train/*` не отдают заголовков CORS: веб-страница в браузере из локальной сети не может прочитать результаты заданий (у остальных маршрутов `Access-Control-Allow-Origin: *` остаётся).

### API обучения LoRA (люди)

Перед каждым запуском и продолжением обучения сервер проверяет свободную VRAM выбранного CUDA-устройства после выгрузки моделей SD/LLM. Если свободно меньше 14 ГиБ, автоматически включается выгрузка слоёв в оперативную память; при достаточной VRAM — выключается. Это общая политика экономии для всех баз, а не установленный минимум памяти каждой модели. Режим и объём свободной VRAM записываются в `train.log`; если измерение недоступно, сервер пишет предупреждение и сохраняет прежние настройки. RAM должна вмещать выгруженные веса; минимальный объём и прохождение полного обучения на физических 8-ГБ картах ещё не установлены. Приведённые ниже старые замеры относятся к обучению без автоматической выгрузки.

Возможность `lora_train`. Обучается LoRA для Z-Image, Moss, SDXL или Flux.2 Klein 4B (ai-toolkit, rank 16; 768 px, у SDXL 1024 px). Модель доступна, только когда на сервере есть все её файлы; ничего тяжёлого не скачивается — сервер передаёт ai-toolkit пути к файлам через вшитый запускатель `aitk_local.py` (из интернета берутся только файлы настроек и токенизатора, мегабайты):

| База | Файлы | Память / шаг на 16 ГБ |
|---|---|---|
| `Z-Image` | `<train>/z_image_turbo_bf16.safetensors`, `<train>/zimage_turbo_training_adapter_v2.safetensors`, `<text_encoder_dir>/qwen_3_4b.safetensors`, `<vae_dir>/ae.safetensors` | 15,4 ГБ / 2,3 с |
| `Moss-Image` | `<models_dir>/moss_image_sft_bf16.safetensors`, `<text_encoder_dir>/qwen35_9b_int8_convrot.safetensors`, в `<vae_dir>` первый из `flux2-klein-vae`, `flux2-vae`, `flux2-vae_small` (`.safetensors`) | 11 ГБ / 2 с |
| `SDXL` | в `<models_dir>` первый из `juggernautXL_ragnarokBy`, `epicrealismXL_pureFix` (`.safetensors`); LoRA подходит к любой SDXL-модели | 10 ГБ / 0,6 с |
| `Flux.2` | `<models_dir>/flux-2-klein-4b.safetensors`, `<text_encoder_dir>/qwen_3_4b.safetensors`, `<vae_dir>/flux2-klein-vae.safetensors` | 12,3 ГБ / 1,7 с |

`<train>` — каталог `train` рядом с `models_dir` (тип моделей `train`). Одно задание за раз; оно занимает весь бюджет видеокарты, задания SD ждут (2000 шагов: SDXL ≈ 21 мин, Klein ≈ 55, Moss ≈ 70, Z-Image ≈ 77). Перед обучением модель SD выгружается. Файлы пропали, пока задание ждало очереди, — задание падает с `base_unavailable`.

```
POST   /api/train/jobs               multipart: name (2–32, a-z0-9_, приводится к нижнему регистру), gender man|woman|person, base Z-Image|Moss-Image|SDXL|Flux.2 (пусто — Z-Image), client, client_ref, start (`false` — создать на паузе, запуск позже через resume), mode full|retrain (пусто — full; всегда 2000 шагов; retrain — заново для существующего человека, берёт базу, пол и Имя из его карточки, 404 если её нет, 409 busy пока он обучается; человеку без LoRA так её выдают), photos (10–100 JPEG/PNG/WebP). Быстрые режимы убраны: `quick`, `continue` и `new_photos` дают 400 invalid_request
       -> 202 Job | 200 Job (такой client + client_ref уже в очереди, идёт или на паузе) | 400 invalid_request | 400 base_unavailable (нет файлов модели) | 409 name_taken | 413 too_large (30 МБ на фото, 300 МБ всего) | 503 not_available
GET    /api/train/jobs?client=       -> {jobs: [Job]}
GET    /api/train/jobs/{id}          -> Job | 404
POST   /api/train/jobs/{id}/cancel   -> 200 Job (cancelled — когда тренер остановится; задание на паузе — сразу)
POST   /api/train/jobs/{id}/pause    -> 200 Job (running → paused, когда тренер остановится; paused — ничего) | 409 not_running
POST   /api/train/jobs/{id}/resume   -> 200 Job (paused → queued; queued/running — ничего) | 409 not_paused
GET    /api/train/bases              -> {bases: [...]}  (базы, у которых есть все файлы, в порядке Z-Image, Moss-Image, SDXL, Flux.2; может быть пустым)
GET    /api/train/people             -> {people: [{name, trigger, gender, base, lora, steps, created_at, identity, previous}]}  (старые записи без base — Z-Image; `lora` пуста, если у человека нет LoRA — только лицо)
POST   /api/train/people             JSON {name, gender, base?, display_name?} -> 200 {person} (карточка без LoRA; лицо добавляется `.../identity`) | 400 invalid_request | 409 name_taken | 409 display_taken | 409 busy
DELETE /api/train/people/{name}      -> 200 | 404 | 409 busy
POST   /api/train/people/{name}/rename  JSON {name} -> 200 {person} | 400 invalid_request | 404 | 409 name_taken
POST   /api/train/faces                  JSON {image_base64, refs: [[512 чисел]] до 100} -> 200 {faces: [{box: [x0,y0,x1,y1] в долях, height_px, score, yaw (градусы), sharpness, embedding, similarity (максимум по refs)}], width, height} | 400 invalid_request|invalid_image (до 4096 px, 16 Мп, тело до 24 МБ) | 503 face_models_missing — на CPU, до 8 лиц, для проверки фото перед обучением
POST   /api/train/people/{name}/rollback  -> 200 {person} (текущая и прошлая версии LoRA меняются местами, повторный вызов возвращает обратно) | 404 | 409 no_previous | 409 busy (человек обучается)
POST   /api/train/people/{name}/identity  multipart: photos (3–100, те же ограничения, что у обучения) -> 200 {person} | 400 invalid_request | 400 too_few_faces (меньше 3 фото с лицом от 60 px) | 404 | 413 too_large | 503 face_models_missing
```

Job: `{id, client, client_ref, name, trigger, gender, base, photos, status: queued|running|paused|completed|failed|cancelled|lost, progress: {step, steps}, error, created_at, started_at, finished_at}`. Кодовое слово — `<name>_<gender>`; в описании пишется оно и `<lora:<name>:1>`. Фото лежат в `<data>/trainjobs/<id>` только пока задание не закончено (в том числе на паузе) и удаляются при любом исходе; `status.json` и `train.log` хранятся 7 дней после окончания. Тренер сохраняется каждые 250 шагов; задание на паузе продолжает с последнего сохранения (переделывается до 250 шагов). Перезапуск или остановка сервера ставит незаконченные задания на паузу. До захвата GPU обучение считает и отпечаток лица человека для `face_swap` (среднее ArcFace w600k_r50 по самому крупному лицу на каждом фото; нужно не меньше 3 лиц); он хранится в `<name>.person.json`, API показывает только `identity: true|false`. Если отпечаток не посчитался, обучение идёт дальше, а у задания `identity: "skipped:too_few_faces|face_models_missing|failed"` (иначе `"done"`); `.../identity` считает его позже по новым фото, которые сразу удаляются. Переименование человека переименовывает файл LoRA (если он есть) и сохраняет отпечаток; стили, где старая LoRA вписана вручную, перестают её находить. Результат — `<lora_dir>/<name>.safetensors` и `<name>.person.json`; удаление человека убирает оба. Человек может существовать без LoRA — с одним лицом для подмены: такой создаётся `POST /api/train/people` и в списках у него `lora` пуста (то же для карточки, чей файл LoRA пропал); переименование и удаление работают, `rollback` отвечает 404. Перед заменой LoRA (retrain) прошлая версия копируется в `<data>/trainprev` (вне папки LoRA — её списки сканируются целиком); карточка человека: `photos_at` (когда отправлены фото последнего обучения), `previous` (есть прошлая версия). Обучение одно — полное, 2000 шагов, с caption dropout 0,05 у Z-Image и Moss. Переименование переносит прошлую версию, удаление убирает. Запросы с заголовком `Origin` (со страницы в браузере) получают `403 forbidden`. Фото уходят только на этот сервер: авторизации у него нет, работайте в доверенной локальной сети.

mDNS: сервис `_imagecaster._tcp`, экземпляр «Imagecaster Server», TXT `version=<version>`. `mdns: false` выключает объявление.

## Компоненты

```
main.go            modes: window+tray / TUI / headless / attach; wiring
desktop/           Windows setup window (Wails) and tray (systray); state rules shared with tests
desktop_windows.go engine of the window build (reuses the headless start path)
portguard.go       port guard listeners
gate.go, proxy.go  GPU gate and reverse proxy for /api/sd/ and /api/llm/
handlers.go        /api/server/* handlers
mdns.go            mDNS announcement
attach/            remote dashboard client over REST
config/            config types, defaults, loading, migration of old configs, data folder
gpu/               nvidia-smi monitor, launch flags by VRAM
gpuqueue/          VRAM budget queue and Lease API
health/            HTTP health checks
hide/              start child processes without console windows on Windows
i18n/              English/Russian strings and language detection
installer/         stable-diffusion.cpp, ONNX Runtime, DWPose (release.go), llama.cpp (llamacpp.go)
llamacpp/          Ollama API over llama-server router: model store, pull, chat/generate conversion, keep_alive
llm_wire.go        llama.cpp wiring: facade on /api/llm/, unload before SD jobs, /api/server/models/llm*
models/            checkpoints, LoRA, VAE, Ollama models
process/           process lifecycle, logs, restarts
tui/               terminal dashboard (Bubble Tea)
```

## Ограничения и что не проверено

- На реальном железе пока не проверены: окно и трей в Windows, запуск на macOS и sd.cpp на macOS.
- Около 8 ГБ без моделей — оценка: sd.cpp с библиотеками CUDA, ONNX Runtime и DWPose — до 3 ГБ, llama.cpp — 0,2–1 ГБ (с CUDA; без общих библиотек sd.cpp — до 1,4 ГБ).
- С llama.cpp: эмбеддинги (`/api/embed`) не поддерживаются (501); `tools` в `/api/chat` не передаются; размер контекста задаётся один на все модели (`llm.context_size`), `options.num_ctx` из запроса не меняет его. Общие библиотеки CUDA sd.cpp и llama.cpp на Windows не проверены вживую (версии совпадают: cudart 12.8 у sd.cpp, сборка llama.cpp под 12.4).
- Минимальная версия драйвера NVIDIA для сборок CUDA 12 не проверена; при старом драйвере sd-server не запустится — обновите драйвер.
- Авторизации нет: не открывайте API за пределы доверенной локальной сети. Идентификаторы аренд не привязаны к владельцу — любой клиент в сети может продлить или отменить любую аренду.
