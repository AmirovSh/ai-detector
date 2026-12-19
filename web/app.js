"use strict";

const form = document.querySelector("#detector-form");
const input = document.querySelector("#text");
const textPane = document.querySelector("#text-pane");
const filePane = document.querySelector("#file-pane");
const sourceChoice = form.querySelector(".source-choice");
const fileSource = document.querySelector("#source-file");
const fileInput = document.querySelector("#file");
const removeFile = document.querySelector("#remove-file");
const fileName = document.querySelector("#file-name");
const modelInput = form.querySelector("#model");
const modelPicker = form.querySelector("#model-picker");
const modelSummary = modelPicker?.querySelector("summary");
const modelOptions = [...form.querySelectorAll(".model-option")];
const modelsStatus = document.querySelector("#models-status");
const thresholdInput = document.querySelector("#threshold-input");
const workspace = document.querySelector("#workspace");
const resizeGrip = document.querySelector("#resize-text");
const singleColumn = window.matchMedia("(max-width: 760px)");
const submit = document.querySelector("#submit");
const statusMessage = document.querySelector("#status");
const resultBody = document.querySelector("#result-body");
const metrics = document.querySelector("#metrics");
const numbers = new Intl.NumberFormat("ru-RU", { maximumFractionDigits: 3 });
const tokenizerCheckIntervalMs = 60_000;
const detectionRevisions = new Map();
let detectionRevision = 0;
let tokenizerCheckPending = false;
let lastTokenizerCheck = 0;
let tokenizerTimer;
let resizeStart;

function showStatus(kind, message) {
    resultBody.dataset.state = kind;
    statusMessage.dataset.kind = kind;
    statusMessage.textContent = message;
}

function formatDecimal(value) {
    return numbers.formatToParts(value)
        .map(part => part.type === "decimal" ? "." : part.value)
        .join("");
}

function showResult(result) {
    showStatus(
        result.is_watermarked ? "detected" : "clear",
        result.is_watermarked ? "Метка обнаружена" : "Метка не обнаружена",
    );
    document.querySelector("#result-model").textContent = result.model;
    document.querySelector("#p-value").textContent = result.p_value.toFixed(2);
    document.querySelector("#threshold").textContent = String(result.threshold);
    document.querySelector("#score").textContent = formatDecimal(result.score);
    document.querySelector("#text-tokens").textContent = numbers.format(result.text_tokens);
    document.querySelector("#scored-tokens").textContent = numbers.format(result.num_scored_tokens);
    document.querySelector("#elapsed").textContent = `${formatDecimal(result.detection_ms)} мс`;
    metrics.hidden = false;
}

function updateModelSummary() {
    const selected = modelOptions.find(option => option.value === modelInput.value);
    const error = selected?.querySelector(".model-error").textContent || "";
    modelSummary.querySelector(".model-name").textContent = modelInput.value || "Выберите модель";
    const summaryError = modelSummary.querySelector(".model-error");
    if (summaryError.textContent !== error) {
        summaryError.textContent = error;
    }
    modelSummary.classList.toggle("is-unavailable", Boolean(error));
}

function showTokenizerStatus(option, status) {
    const failed = status !== 200;
    option.classList.toggle("is-unavailable", failed);
    option.querySelector(".model-error").textContent = failed ? `HTTP ${status}` : "";
}

function updateTokenizerAfterDetection(model, status) {
    const option = modelOptions.find(option => option.value === model);
    if (option && Number.isInteger(status)) {
        detectionRevisions.set(model, ++detectionRevision);
        showTokenizerStatus(option, status);
        updateModelSummary();
    }
}

function scheduleTokenizerCheck() {
    clearTimeout(tokenizerTimer);
    if (!document.hidden) {
        const delay = Math.max(0, lastTokenizerCheck + tokenizerCheckIntervalMs - performance.now());
        tokenizerTimer = setTimeout(checkTokenizers, delay);
    }
}

async function checkTokenizers() {
    if (tokenizerCheckPending) {
        return;
    }
    tokenizerCheckPending = true;
    lastTokenizerCheck = performance.now();
    const revision = detectionRevision;
    try {
        const response = await fetch("/api/models", {
            credentials: "same-origin",
            headers: { Accept: "application/json" },
        });
        if (response.status === 401 || response.status === 403) {
            modelsStatus.textContent = "У вашей учётной записи нет доступа к проверке токенайзеров.";
            return;
        }
        if (!response.ok) {
            throw new Error("Tokenizer check failed");
        }
        const { tokenizer_status: statuses } = await response.json();
        for (const option of modelOptions) {
            const status = statuses?.[option.value];
            // A probe already in flight must not replace a newer detection result.
            if (Number.isInteger(status) && (detectionRevisions.get(option.value) ?? 0) <= revision) {
                showTokenizerStatus(option, status);
            }
        }
        updateModelSummary();
        modelsStatus.textContent = "";
    } catch {
        modelsStatus.textContent = "Не удалось проверить токенайзеры.";
    } finally {
        tokenizerCheckPending = false;
        scheduleTokenizerCheck();
    }
}

function failureMessage(status, error) {
    switch (error?.code) {
        case "unsupported_file":
            return "Этот формат не поддерживается. Выберите DOCX, PPTX, XLSX или текстовый файл.";
        case "empty_file":
            return "В файле нет текста для проверки.";
        case "invalid_text_encoding":
            return "Сохраните текстовый файл в кодировке UTF-8.";
        case "invalid_xlsx":
            return "Не удалось прочитать книгу Excel. Проверьте, что файл открывается в Excel.";
        case "invalid_docx":
            return "Не удалось прочитать документ Word. Проверьте, что файл открывается в Word.";
        case "invalid_pptx":
            return "Не удалось прочитать презентацию. Проверьте, что файл открывается в PowerPoint.";
        case "file_too_large":
            return "Файл или его содержимое превышает допустимый размер.";
    }
    if (status === 401) {
        return "Войдите в сервис и повторите проверку.";
    }
    if (status === 403) {
        if (error?.code === "model_not_enabled") {
            return "Для выбранной модели проверка метки отключена.";
        }
        return "У вашей учётной записи нет доступа к проверке.";
    }
    if (status === 502) {
        return "Токенайзер недоступен. Повторите проверку позже.";
    }
    if (status === 504) {
        return "Токенайзер не ответил вовремя. Повторите проверку.";
    }
    if (status === 413) {
        return "Текст или файл превышает допустимый размер запроса.";
    }
    if (status === 400) {
        const limit = /^Text exceeds the limit of (\d+) tokens\.$/.exec(error?.error);
        if (limit) {
            return `Текст превышает лимит в ${numbers.format(Number(limit[1]))} токенов.`;
        }
    }
    return "Не удалось проверить текст. Повторите попытку.";
}

resizeGrip.addEventListener("pointerdown", event => {
    if (event.button !== 0 || resizeStart) {
        return;
    }
    event.preventDefault();
    resizeStart = {
        pointer: event.pointerId,
        x: event.pageX,
        y: event.pageY,
        width: form.offsetWidth,
        height: input.offsetHeight,
    };
    resizeGrip.setPointerCapture(event.pointerId);
});

resizeGrip.addEventListener("pointermove", event => {
    if (resizeStart?.pointer !== event.pointerId) {
        return;
    }
    if (!singleColumn.matches) {
        const width = Math.max(0, resizeStart.width + event.pageX - resizeStart.x);
        workspace.style.setProperty("--editor-width", `${width}px`);
    }
    const height = Math.max(0, resizeStart.height + event.pageY - resizeStart.y);
    input.style.setProperty("--editor-height", `${height}px`);
});

resizeGrip.addEventListener("lostpointercapture", () => {
    resizeStart = undefined;
});

if (modelPicker) {
    for (const option of modelOptions) {
        option.addEventListener("click", () => {
            modelInput.value = option.value;
            for (const item of modelOptions) {
                item.setAttribute("aria-pressed", String(item === option));
            }
            updateModelSummary();
            modelPicker.open = false;
            modelSummary.focus();
        });
    }
    modelPicker.addEventListener("toggle", () => {
        if (modelPicker.open) {
            const selected = modelOptions.find(option => option.value === modelInput.value);
            (selected || modelOptions[0]).focus();
        }
    });
    modelPicker.addEventListener("keydown", event => {
        if (event.key === "Escape" && modelPicker.open) {
            event.preventDefault();
            modelPicker.open = false;
            modelSummary.focus();
        }
        if (event.key === "ArrowDown" || event.key === "ArrowUp") {
            event.preventDefault();
            if (!modelPicker.open) {
                modelPicker.open = true;
                return;
            }
            const index = modelOptions.indexOf(event.target);
            const direction = event.key === "ArrowDown" ? 1 : -1;
            modelOptions[Math.min(Math.max(index + direction, 0), modelOptions.length - 1)].focus();
        }
    });
    modelPicker.addEventListener("focusout", event => {
        if (event.relatedTarget && !modelPicker.contains(event.relatedTarget)) {
            modelPicker.open = false;
        }
    });
    document.addEventListener("click", event => {
        if (!modelPicker.contains(event.target)) {
            modelPicker.open = false;
        }
    });
    document.addEventListener("visibilitychange", scheduleTokenizerCheck);
    checkTokenizers();
}

function updateSource() {
    const fileMode = fileSource.checked;
    textPane.hidden = fileMode;
    filePane.hidden = !fileMode;
}

sourceChoice.addEventListener("change", updateSource);
function updateFileSelection() {
    const file = fileInput.files[0];
    fileName.textContent = file?.name || "";
    removeFile.hidden = !file;
}
fileInput.addEventListener("change", updateFileSelection);
removeFile.addEventListener("click", () => {
    fileInput.value = "";
    updateFileSelection();
    fileInput.focus();
});
updateFileSelection();
updateSource();

form.addEventListener("submit", async (event) => {
    event.preventDefault();
    if (submit.disabled) {
        return;
    }
    metrics.hidden = true;
    const fileMode = fileSource.checked;
    const file = fileMode ? fileInput.files[0] : undefined;
    const text = input.value;
    if (fileMode ? !file : !text.trim()) {
        showStatus("error", fileMode ? "Выберите файл для проверки." : "Введите текст для проверки.");
        (fileMode ? fileInput : input).focus();
        return;
    }

    const model = modelInput?.value;
    if (!model) {
        showStatus("error", "Выберите модель для проверки.");
        if (modelPicker) {
            modelPicker.open = true;
        }
        return;
    }
    const request = { model };
    if (thresholdInput.value || thresholdInput.validity.badInput) {
        const threshold = thresholdInput.valueAsNumber;
        if (!(threshold > 0 && threshold < 1)) {
            showStatus("error", "Укажите порог p-value больше 0 и меньше 1.");
            thresholdInput.focus();
            return;
        }
        request.threshold = threshold;
    }

    const headers = { Accept: "application/json" };
    let body;
    if (file) {
        body = new FormData();
        body.set("file", file);
        for (const [field, value] of Object.entries(request)) {
            body.set(field, value);
        }
    } else {
        headers["Content-Type"] = "application/json";
        body = JSON.stringify({ ...request, text });
    }

    submit.disabled = true;
    submit.textContent = "Проверяем…";
    showStatus("loading", file ? "Читаем файл и проверяем метку…" : "Получаем токены и проверяем метку…");
    try {
        const response = await fetch(form.action, {
            method: "POST",
            credentials: "same-origin",
            headers,
            body,
        });
        if (response.ok) {
            showResult(await response.json());
            updateTokenizerAfterDetection(model, 200);
        } else {
            const error = await response.json().catch(() => null);
            updateTokenizerAfterDetection(model, Number(response.headers.get("X-Tokenizer-Status") ?? NaN));
            showStatus("error", failureMessage(response.status, error));
        }
    } catch {
        showStatus("error", "Не удалось связаться с сервисом проверки. Повторите попытку.");
    } finally {
        submit.disabled = false;
        submit.textContent = "Проверить";
    }
});
