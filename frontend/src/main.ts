import { BookService } from "../bindings/tingbook";
import { Events } from "@wailsio/runtime";

// ========= 状态 =========

interface ChapterInfo {
    index: number;
    title: string;
    sentence_count: number;
    start_idx: number;
}

interface BookMeta {
    path: string;
    title: string;
    size: number;
    has_chapter: boolean;
    chapter_count: number;
    modified: string;
}

const state = {
    bookPath: "" as string,
    bookTitle: "" as string,
    chapters: [] as ChapterInfo[],
    sentences: [] as string[],   // 当前章节的句子（局部索引）
    chIdx: 0,                    // 当前章节
    sentIdx: 0,                  // 当前句子（章节内局部索引）
    playing: false,
    speed: 1.0,
    speaker: 0,
    audio: new Audio(),
    audioUrl: "" as string,
    cache: new Map<number, Blob>(), // 绝对句索引 → WAV Blob
    // 合成队列：串行执行（sherpa-onnx 引擎不支持并发），当前句优先级高于预取句
    pending: [] as { abs: number; text: string; priority: number; promise: Promise<Blob | null>; resolve: (b: Blob | null) => void }[],
    synthRunning: false,
    runningJob: null as { abs: number; promise: Promise<Blob | null> } | null,
};

const $ = (id: string) => document.getElementById(id)!;

// ========= 工具 =========

let toastTimer: ReturnType<typeof setTimeout>;
function toast(msg: string) {
    const el = $("toast");
    el.innerText = msg;
    el.classList.add("is-visible");
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => el.classList.remove("is-visible"), 3000);
}

function loading(show: boolean, text = "加载中…") {
    $("loading").classList.toggle("hidden", !show);
    $("loading-text").innerText = text;
}

function fmtSize(n: number): string {
    if (n > 1024 * 1024) return (n / 1024 / 1024).toFixed(1) + " MB";
    return Math.max(1, Math.round(n / 1024)) + " KB";
}

// Wails v3 会把 Go []byte 序列化成 base64 字符串，这里兼容两种形态
function toWavBlob(data: string | Uint8Array | null): Blob | null {
    if (data == null) return null;
    if (data instanceof Uint8Array) return new Blob([data], { type: "audio/wav" });
    const bin = atob(data);
    const bytes = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
    return new Blob([bytes], { type: "audio/wav" });
}

// 绝对句索引 = 章节起始 + 章节内偏移
function absIdx(chIdx: number, local: number): number {
    const ch = state.chapters[chIdx];
    return ch ? ch.start_idx + local : local;
}

// ========= 书架 =========

async function loadLibrary(dir?: string) {
    loading(true, "扫描书籍…");
    try {
        const books = (await BookService.ScanBooks(dir ?? $("books-dir").value)) as BookMeta[] ?? [];
        renderBooks(books);
    } catch (err) {
        toast("扫描失败: " + err);
    } finally {
        loading(false);
    }
}

function renderBooks(books: BookMeta[]) {
    const grid = $("book-grid");
    grid.innerHTML = "";
    $("lib-empty").classList.toggle("hidden", books.length > 0);
    $("lib-count").innerText = books.length
        ? `共 ${books.length} 本 · 点击封面开始收听`
        : "";

    for (const b of books) {
        // 标题哈希 → 确定性封面色相
        let hash = 0;
        for (const c of b.title) hash = (hash * 31 + c.charCodeAt(0)) % 360;
        const firstChar = [...b.title.replace(/^《|》.*$/g, "")][0] ?? "书";

        const card = document.createElement("div");
        card.className = "book-card";
        card.innerHTML = `
            <div class="book-cover" style="--hue:${hash}">
                <span class="book-cover-char"></span>
                <span class="book-cover-label">BOOK</span>
            </div>
            <div class="book-title"></div>
            <div class="book-meta"></div>`;
        (card.querySelector(".book-cover-char") as HTMLElement).innerText = firstChar;
        (card.querySelector(".book-title") as HTMLElement).innerText = b.title;
        const meta = card.querySelector(".book-meta") as HTMLElement;
        meta.innerHTML = b.chapter_count > 0
            ? `<span class="badge">${b.chapter_count} 章</span><span>${fmtSize(b.size)}</span>`
            : `<span>${fmtSize(b.size)}</span>`;
        card.addEventListener("click", () => openBook(b.path));
        grid.appendChild(card);
    }
}

// ========= 打开书 / 渲染 =========

async function openBook(path: string) {
    loading(true, "打开书籍…");
    try {
        await BookService.OpenBook(path);
        const detail = await BookService.GetBookDetail(path) as any;
        state.bookPath = path;
        state.bookTitle = detail.title ?? path;
        state.chapters = (detail.chapters ?? []) as ChapterInfo[];

        // 恢复进度
        let chIdx = 0, sentIdx = 0;
        const progress = await BookService.GetProgress(path);
        if (progress && progress.chapter_idx > 0 || (progress && progress.sentence_idx > 0)) {
            chIdx = Math.min(progress!.chapter_idx, state.chapters.length - 1);
            sentIdx = Math.max(0, progress!.sentence_idx - state.chapters[chIdx].start_idx);
        }

        showReader();
        renderToc();
        await loadChapter(chIdx, sentIdx, false);
    } catch (err) {
        toast("打开失败: " + err);
    } finally {
        loading(false);
    }
}

function showReader() {
    $("view-library").classList.add("hidden");
    $("view-reader").classList.remove("hidden");
    $("rd-title").innerText = state.bookTitle;
}

function renderToc() {
    const list = $("toc-list");
    list.innerHTML = "";
    $("toc-count").innerText = state.chapters.length ? `${state.chapters.length} 章` : "";
    state.chapters.forEach((ch, i) => {
        const item = document.createElement("div");
        item.className = "toc-item";
        item.dataset.idx = String(i);
        item.innerText = `${i + 1}. ${ch.title}`;
        item.addEventListener("click", () => {
            stopPlayback();
            loadChapter(i, 0, true);
        });
        list.appendChild(item);
    });
}

async function loadChapter(chIdx: number, sentIdx = 0, scrollTop = true) {
    loading(true, "加载章节…");
    try {
        state.chIdx = chIdx;
        state.sentIdx = sentIdx;
        state.sentences = (await BookService.GetChapterSentences(state.bookPath, chIdx)) ?? [];

        $("chapter-title").innerText = state.chapters[chIdx]?.title ?? "";

        // 章节列表高亮
        document.querySelectorAll(".toc-item").forEach(el => {
            el.classList.toggle("active", Number((el as HTMLElement).dataset.idx) === chIdx);
        });
        // 目录滚动到当前章节
        document.querySelector(".toc-item.active")?.scrollIntoView({ block: "nearest" });

        renderSentences();
        updatePlayerUI();
        if (scrollTop) $("rd-content").scrollTop = 0;
    } finally {
        loading(false);
    }
}

function renderSentences() {
    const box = $("sentences");
    box.innerHTML = "";
    state.sentences.forEach((text, i) => {
        const p = document.createElement("p");
        p.className = "sent";
        p.dataset.idx = String(i);
        p.innerText = text;
        p.addEventListener("click", () => {
            state.sentIdx = i;
            startPlayback();
        });
        box.appendChild(p);
    });
    highlightSentence();
}

function highlightSentence() {
    document.querySelectorAll(".sent.active").forEach(el => el.classList.remove("active"));
    const cur = document.querySelector(`.sent[data-idx="${state.sentIdx}"]`) as HTMLElement | null;
    if (cur) {
        cur.classList.add("active");
        cur.scrollIntoView({ block: "center" });
    }
    updatePlayerUI();
}

function updatePlayerUI() {
    const total = state.sentences.length;
    $("pos-label").innerText = total ? `${state.sentIdx + 1}/${total}` : "-";
    $("total-label").innerText = `第 ${state.chIdx + 1}/${state.chapters.length} 章`;
    $("pos-fill").style.width = total ? `${((state.sentIdx + 1) / total) * 100}%` : "0%";
    const btn = $("btn-play");
    const icon = state.playing
        ? `<svg viewBox="0 0 24 24" fill="currentColor"><rect x="6" y="5" width="4" height="14" rx="1"/><rect x="14" y="5" width="4" height="14" rx="1"/></svg>`
        : `<svg viewBox="0 0 24 24" fill="currentColor"><path d="M7 4.8v14.4c0 .9 1 1.5 1.8 1L20.6 13a1.2 1.2 0 0 0 0-2L8.8 3.8A1.2 1.2 0 0 0 7 4.8z"/></svg>`;
    if (btn.dataset.icon !== (state.playing ? "pause" : "play")) {
        btn.innerHTML = icon;
        btn.dataset.icon = state.playing ? "pause" : "play";
    }
}

// ========= TTS 播放器（串行合成队列） =========
//
// 同一时刻只向引擎发一个合成请求：当前句 priority=0，预取句 priority=1。
// 播放当前句期间，后两句已在后台排队合成，播完即可无缝衔接；
// 用户点击跳句时，该句以高优先级插队，最多等一个正在进行的合成。

function requestSynth(abs: number, text: string, priority: number): Promise<Blob | null> {
    const cached = state.cache.get(abs);
    if (cached) return Promise.resolve(cached);

    // 已在队列中或正在合成：必要时提升优先级
    let job = state.pending.find(j => j.abs === abs);
    if (!job && state.runningJob?.abs === abs) {
        return state.runningJob.promise;
    }
    if (job) {
        if (priority < job.priority) {
            job.priority = priority;
            state.pending.sort((a, b) => a.priority - b.priority);
        }
        return job.promise;
    }

    let resolve!: (b: Blob | null) => void;
    const promise = new Promise<Blob | null>(r => (resolve = r));
    job = { abs, text, priority, promise, resolve };
    state.pending.push(job);
    state.pending.sort((a, b) => a.priority - b.priority);
    pumpSynth();
    return promise;
}

async function pumpSynth() {
    if (state.synthRunning) return;
    const job = state.pending.shift();
    if (!job) return;

    state.synthRunning = true;
    state.runningJob = job;
    try {
        const [data] = await BookService.Synthesize(job.text, state.speaker, state.speed);
        const blob = toWavBlob(data as string | Uint8Array | null);
        if (blob) {
            state.cache.set(job.abs, blob);
            if (state.cache.size > 80) {
                // 简单清理：删最早的 20 条
                let n = 0;
                for (const k of state.cache.keys()) {
                    state.cache.delete(k);
                    if (++n >= 20) break;
                }
            }
        }
        job.resolve(blob);
    } catch (err) {
        console.error("合成失败:", err);
        job.resolve(null);
    } finally {
        state.synthRunning = false;
        state.runningJob = null;
        pumpSynth();
    }
}

// 清空队列（语速/音色变化后，排队中的合成结果已作废）
function clearSynthQueue() {
    const jobs = state.pending.splice(0);
    for (const j of jobs) j.resolve(null);
}

function playBlob(blob: Blob, onEnded: () => void) {
    if (state.audioUrl) URL.revokeObjectURL(state.audioUrl);
    state.audioUrl = URL.createObjectURL(blob);
    state.audio.src = state.audioUrl;
    state.audio.onended = onEnded;
    state.audio.play().catch(err => toast("播放失败: " + err));
}

async function playCurrent() {
    if (state.sentIdx >= state.sentences.length) state.sentIdx = 0;
    const abs = absIdx(state.chIdx, state.sentIdx);
    const text = state.sentences[state.sentIdx];

    $("tts-status").innerText = state.cache.has(abs) ? "" : "合成中…";
    const blob = await requestSynth(abs, text, 0);
    $("tts-status").innerText = "";

    if (!state.playing) return; // 播放被暂停/停止
    if (!blob) {
        toast("本句合成失败，跳到下一句");
        advance();
        return;
    }
    highlightSentence();
    saveProgress();
    playBlob(blob, () => {
        if (!state.playing) return;
        advance();
    });

    // 双句预取：当前句开始播放后，后台串行合成接下来的两句
    for (const off of [1, 2]) {
        const nextLocal = state.sentIdx + off;
        if (nextLocal >= state.sentences.length) break; // 只在当前章内预取
        const nextAbs = absIdx(state.chIdx, nextLocal);
        requestSynth(nextAbs, state.sentences[nextLocal], 1);
    }
}

function advance() {
    if (state.sentIdx + 1 < state.sentences.length) {
        state.sentIdx++;
        playCurrent();
    } else if (state.chIdx + 1 < state.chapters.length) {
        // 自动进入下一章
        loadChapter(state.chIdx + 1, 0, true).then(() => {
            if (state.playing) playCurrent();
        });
    } else {
        // 全书播完
        state.playing = false;
        updatePlayerUI();
        toast("本书播完啦 🎉");
    }
}

function startPlayback() {
    state.playing = true;
    updatePlayerUI();
    playCurrent();
}

function pausePlayback() {
    state.playing = false;
    state.audio.pause();
    updatePlayerUI();
}

function stopPlayback() {
    state.playing = false;
    state.audio.pause();
    updatePlayerUI();
}

function saveProgress() {
    BookService.SaveProgress(
        state.bookPath,
        state.chIdx,
        absIdx(state.chIdx, state.sentIdx),
        state.speed,
        state.speaker,
    ).catch(() => {});
}

// ========= 事件绑定 =========

$("btn-rescan").addEventListener("click", () => {
    const dir = $("books-dir").value.trim();
    if (!dir) return toast("请先填写书籍目录");
    BookService.SetBooksDir(dir).catch(() => {});
    loadLibrary(dir);
});

$("books-dir").addEventListener("keydown", e => {
    if (e.key === "Enter") $("btn-rescan").click();
});

$("btn-back").addEventListener("click", () => {
    stopPlayback();
    $("view-reader").classList.add("hidden");
    $("view-library").classList.remove("hidden");
});

$("btn-toc").addEventListener("click", () => $("toc-panel").classList.toggle("hidden"));

$("btn-play").addEventListener("click", () => {
    if (state.playing) pausePlayback();
    else startPlayback();
});

$("btn-prev").addEventListener("click", () => {
    const wasPlaying = state.playing;
    pausePlayback();
    state.sentIdx = Math.max(0, state.sentIdx - 1);
    highlightSentence();
    if (wasPlaying) startPlayback();
});

$("btn-next").addEventListener("click", () => {
    const wasPlaying = state.playing;
    pausePlayback();
    state.sentIdx = Math.min(state.sentences.length - 1, state.sentIdx + 1);
    highlightSentence();
    if (wasPlaying) startPlayback();
});

$("btn-prev-ch").addEventListener("click", () => {
    if (state.chIdx > 0) {
        const wasPlaying = state.playing;
        stopPlayback();
        loadChapter(state.chIdx - 1, 0, true).then(() => wasPlaying && startPlayback());
    }
});

$("btn-next-ch").addEventListener("click", () => {
    if (state.chIdx + 1 < state.chapters.length) {
        const wasPlaying = state.playing;
        stopPlayback();
        loadChapter(state.chIdx + 1, 0, true).then(() => wasPlaying && startPlayback());
    }
});

// ========= 自定义下拉框 =========
// WebKitGTK 的原生 <select> 需要长按才弹出，改用自绘下拉：单击展开、选择后收起。

interface DdOption { value: string; label: string }

let openDropdownEl: HTMLElement | null = null;

function closeOpenDropdown() {
    if (openDropdownEl) {
        openDropdownEl.classList.remove("open");
        openDropdownEl.querySelector(".dd-list")?.classList.add("hidden");
        openDropdownEl = null;
    }
}

function createDropdown(
    el: HTMLElement,
    options: DdOption[],
    initial: string,
    onChange: (v: string) => void,
) {
    let current = initial;
    el.innerHTML = `
        <button type="button" class="dd-btn">
            <span class="dd-label"></span>
            <svg class="dd-caret" viewBox="0 0 10 6"><path d="M1 1l4 4 4-4" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round"/></svg>
        </button>
        <div class="dd-list hidden"></div>`;
    const label = el.querySelector(".dd-label") as HTMLElement;
    const list = el.querySelector(".dd-list") as HTMLElement;

    function labelFor(v: string): string {
        return options.find(o => o.value === v)?.label ?? options[0]?.label ?? "";
    }
    label.innerText = labelFor(current);

    function renderList() {
        list.innerHTML = "";
        for (const opt of options) {
            const item = document.createElement("div");
            item.className = "dd-item" + (opt.value === current ? " selected" : "");
            item.innerText = opt.label;
            item.addEventListener("click", e => {
                e.stopPropagation();
                current = opt.value;
                label.innerText = opt.label;
                closeOpenDropdown();
                onChange(opt.value);
            });
            list.appendChild(item);
        }
        const sel = list.querySelector(".dd-item.selected") as HTMLElement | null;
        if (sel) sel.scrollIntoView({ block: "center" });
    }

    (el.querySelector(".dd-btn") as HTMLButtonElement).addEventListener("click", e => {
        e.stopPropagation();
        if (el.classList.contains("open")) {
            closeOpenDropdown();
            return;
        }
        closeOpenDropdown();
        renderList();
        list.classList.remove("hidden");
        el.classList.add("open");
        openDropdownEl = el;
    });
}

// 点击别处时收起
document.addEventListener("click", () => closeOpenDropdown());

// 睡眠定时下拉
const sleepOptions: DdOption[] = [
    { value: "0", label: "定时" },
    { value: "15", label: "15 分钟" },
    { value: "30", label: "30 分钟" },
    { value: "45", label: "45 分钟" },
    { value: "60", label: "60 分钟" },
];
function applySleep(v: string) {
    BookService.SetSleepTimer(Number(v));
    const m = Number(v);
    if (m > 0) toast(`将在 ${m} 分钟后暂停`);
}
createDropdown($("dd-sleep"), sleepOptions, "0", applySleep);

// 后端定时器到点：暂停播放并重置下拉显示
Events.On("sleep:pause", () => {
    pausePlayback();
    const el = $("dd-sleep");
    el.innerHTML = "";
    createDropdown(el, sleepOptions, "0", applySleep);
    toast("睡眠定时结束，已暂停播放");
});

// 语速下拉
createDropdown($("dd-speed"), [
    { value: "0.6", label: "0.6x" },
    { value: "0.8", label: "0.8x" },
    { value: "1", label: "1.0x" },
    { value: "1.2", label: "1.2x" },
    { value: "1.5", label: "1.5x" },
    { value: "2", label: "2.0x" },
], state.speed.toString(), v => {
    state.speed = Number(v);
    state.cache.clear(); // 语速变了，缓存和排队中的合成都作废
    clearSynthQueue();
    saveProgress();
});

// 音色下拉（选项在 init 里填充）
let ddVoiceOptions: DdOption[] = [];
createDropdown($("dd-voice"), ddVoiceOptions, "0", v => {
    state.speaker = Number(v);
    state.cache.clear();
    clearSynthQueue();
    saveProgress();
});

function updateVoiceDropdown(voices: any[]) {
    ddVoiceOptions = voices.map(v => ({ value: String(v.id), label: v.name }));
    // 重建音色下拉：重新挂载事件最简单的方式是清空后再次 create
    const el = $("dd-voice");
    el.innerHTML = "";
    const initial = ddVoiceOptions.find(o => o.value === String(state.speaker))
        ? String(state.speaker)
        : (ddVoiceOptions[0]?.value ?? "0");
    if (!ddVoiceOptions.some(o => o.value === String(state.speaker))) {
        state.speaker = Number(initial);
    }
    createDropdown(el, ddVoiceOptions, initial, v => {
        state.speaker = Number(v);
        state.cache.clear();
        clearSynthQueue();
        saveProgress();
    });
}

document.addEventListener("keydown", e => {
    if ($("view-reader").classList.contains("hidden")) return;
    if ((e.target as HTMLElement).tagName === "INPUT" || (e.target as HTMLElement).tagName === "SELECT") return;
    if (e.code === "Space") { e.preventDefault(); $("btn-play").click(); }
    else if (e.code === "ArrowLeft") $("btn-prev").click();
    else if (e.code === "ArrowRight") $("btn-next").click();
});

// ========= 初始化 =========

(async function init() {
    try {
        const info = await BookService.GetTTSInfo() as any;
        if (!info.ready) {
            $("tts-status").innerText = "TTS 不可用";
            toast("TTS 引擎未就绪: " + (info.error ?? "未知原因"));
        }

        const voices = (await BookService.GetVoices()) as any[] ?? [];
        updateVoiceDropdown(voices);

        const dir = await BookService.GetBooksDir();
        $("books-dir").value = dir;
        await loadLibrary(dir);
    } catch (err) {
        toast("初始化失败: " + err);
    }
})();
