<template>
  <div class="stream-container" ref="containerRef" tabindex="0" @keydown="onKeyDown" @keyup="onKeyUp">
    <div class="canvas-wrapper">
      <div class="canvas-stage" :style="{ '--video-ar': String(videoAspectRatio) }">
        <canvas
          ref="canvasRef"
          class="stream-canvas"
          width="1920"
          height="1080"
          @pointerdown="onPointerDown"
          @pointermove="onPointerMove"
          @pointerup="onPointerUp"
          @pointercancel="onPointerCancel"
          @wheel.prevent="onWheel"
          @contextmenu.prevent
        />
        <div
          v-if="showRemoteCursor && stream.pcOnline && remoteCursor.visible"
          class="remote-cursor"
          :class="{
            'is-centered': remoteCursor.css === 'text' || remoteCursor.css === 'crosshair',
            'is-hand': remoteCursor.css === 'pointer',
          }"
          :style="{ left: `${(remoteCursor.x * 100).toFixed(3)}%`, top: `${(remoteCursor.y * 100).toFixed(3)}%` }"
          aria-hidden="true"
        >
          <svg v-if="remoteCursor.css === 'text'" width="14" height="20" viewBox="0 0 14 20" fill="none">
            <path d="M4 2H10M4 18H10M7 2V18" stroke="#0f172a" stroke-width="3" stroke-linecap="round"/>
            <path d="M4 2H10M4 18H10M7 2V18" stroke="#38bdf8" stroke-width="1.5" stroke-linecap="round"/>
          </svg>
          <svg v-else-if="remoteCursor.css === 'crosshair'" width="18" height="18" viewBox="0 0 18 18" fill="none">
            <path d="M9 1V17M1 9H17" stroke="#0f172a" stroke-width="3" stroke-linecap="round"/>
            <path d="M9 1V17M1 9H17" stroke="#38bdf8" stroke-width="1.5" stroke-linecap="round"/>
          </svg>
          <svg v-else-if="remoteCursor.css === 'pointer'" width="20" height="22" viewBox="0 0 20 22" fill="none">
            <path d="M7.5 1.5C6.7 1.5 6 2.2 6 3V10.5L4.3 9.2C3.6 8.7 2.6 8.8 2.1 9.5C1.6 10.1 1.7 11.1 2.3 11.6L6.6 15.8C7.6 16.8 8.9 17.5 10.4 17.5H13.5C15.7 17.5 17.5 15.7 17.5 13.5V8.5C17.5 7.7 16.8 7 16 7C15.7 7 15.4 7.1 15.2 7.2C15 6.5 14.3 6 13.5 6C13.2 6 12.9 6.1 12.6 6.3C12.3 5.6 11.7 5.2 11 5.2C10.6 5.2 10.3 5.3 10 5.5V3C10 2.2 9.3 1.5 8.5 1.5H7.5Z" fill="#e0f2fe" stroke="#0284c7" stroke-width="1.5" stroke-linejoin="round"/>
          </svg>
          <svg v-else width="18" height="22" viewBox="0 0 18 22" fill="none">
            <path d="M1.5 1.5L1.5 17.5L5.8 13.4L8.8 19.8L11.2 18.7L8.2 12.3L14.2 12.3L1.5 1.5Z" fill="#e0f2fe" stroke="#0284c7" stroke-width="1.6" stroke-linejoin="round"/>
          </svg>
        </div>
      </div>
    </div>

    <div v-if="!isSupported" class="overlay">
      <div class="overlay-card">
        <div class="overlay-icon icon-danger">
          <svg width="32" height="32" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round">
            <circle cx="12" cy="12" r="10" />
            <line x1="12" y1="8" x2="12" y2="12" />
            <line x1="12" y1="16" x2="12.01" y2="16" />
          </svg>
        </div>
        <h2>WebCodecs не поддерживается</h2>
        <p>Для ультранизкой задержки требуется WebCodecs API (VideoDecoder).</p>
        <div class="hint-block">
          <div>• <b>Chrome / Edge / Brave:</b> поддерживается из коробки</div>
          <div>• <b>Firefox / LibreWolf:</b> в <code>about:config</code>:</div>
          <div style="padding-left: 1rem; margin-top: 0.25rem;">1. <code>dom.media.webcodecs.enabled</code> = <code>true</code></div>
          <div style="padding-left: 1rem;">2. <code>privacy.resistFingerprinting</code> = <code>false</code> (или исключите домен)</div>
          <div style="padding-left: 1rem; margin-top: 0.25rem; font-style: italic;">После изменения перезапустите браузер</div>
        </div>
        <button class="btn-action" @click="returnToLogin">
          Вернуться назад
        </button>
      </div>
    </div>

    <div v-else-if="isDisconnected" class="overlay">
      <div class="overlay-card">
        <div class="overlay-icon icon-danger">
          <svg width="32" height="32" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round">
            <circle cx="12" cy="12" r="10" />
            <line x1="15" y1="9" x2="9" y2="15" />
            <line x1="9" y1="9" x2="15" y2="15" />
          </svg>
        </div>
        <h2>Сессия завершена</h2>
        <p>Соединение с сервером было закрыто</p>
        <button class="btn-action" @click="returnToLogin">
          Вернуться ко входу
        </button>
      </div>
    </div>

    <div v-else-if="!stream.connected" class="overlay">
      <div class="overlay-card">
        <div class="overlay-icon">
          <svg width="32" height="32" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round">
            <circle cx="12" cy="12" r="10" />
            <polyline points="12 6 12 12 14 14" />
          </svg>
        </div>
        <h2>Подключение</h2>
        <p>Установка связи с сервером...</p>
      </div>
    </div>

    <div v-else-if="!stream.pcOnline" class="overlay">
      <div class="overlay-card">
        <div class="overlay-icon">
          <svg width="32" height="32" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round">
            <rect width="20" height="14" x="2" y="3" rx="2" />
            <line x1="8" x2="16" y1="21" y2="21" />
            <line x1="12" x2="12" y1="17" y2="21" />
          </svg>
        </div>
        <h2>Компьютер не в сети</h2>
        <p>Десктоп-агент Deskrift ожидает подключения на ПК</p>
      </div>
    </div>

    <div
      v-if="stream.connected && stream.pcOnline && showStreamDiagnostic"
      class="diag-pill"
    >
      <span>Кадры: {{ stats.rxFrames }} (ключ: {{ stats.rxKeys }}, декод: {{ stats.decodedFrames }})</span>
      <span v-if="stats.lastError" class="diag-err">• {{ stats.lastError }}</span>
    </div>

    <div
      ref="toolbarRef"
      class="toolbar-dock"
      :class="{ collapsed: isToolbarCollapsed, dragging: isDraggingToolbar }"
      :style="toolbarStyle"
      @mouseenter="isToolbarVisible = true"
      @mouseleave="isToolbarVisible = false"
      @pointerdown.stop
      @pointermove.stop
      @pointerup.stop
      @keydown.stop
      @keyup.stop
      @copy.stop.prevent
      @cut.stop.prevent
    >
      <div
        class="toolbar"
        :class="{ visible: isToolbarVisible || isDraggingToolbar || showStatsPopover }"
      >
        <button
          class="drag-handle"
          type="button"
          title="Перетащить панель в любое место"
          @pointerdown.stop.prevent="startToolbarDrag"
        >
          <svg width="12" height="14" viewBox="0 0 12 14" fill="currentColor" aria-hidden="true">
            <circle cx="3" cy="3" r="1.2" /><circle cx="9" cy="3" r="1.2" />
            <circle cx="3" cy="7" r="1.2" /><circle cx="9" cy="7" r="1.2" />
            <circle cx="3" cy="11" r="1.2" /><circle cx="9" cy="11" r="1.2" />
          </svg>
        </button>
        <span class="status-dot" :class="{ online: stream.pcOnline && stream.connected }" />

        <template v-if="!isToolbarCollapsed">
          <span class="status-label">{{ stream.pcOnline ? 'В сети' : 'Ожидание' }}</span>

          <button
            v-if="stream.pcOnline && stream.connected"
            type="button"
            class="hud-metrics-btn"
            :class="{ 'is-active': showStatsPopover }"
            @click="toggleStatsPopover"
            title="Нажмите для подробной статистики"
          >
            {{ liveMetrics.fps }} FPS · {{ formattedBandwidth }}
          </button>

          <label class="hud-select-wrap" title="Качество видеопотока">
            <select
              class="hud-select"
              :value="stream.quality"
              @change="onQualityChange"
            >
              <option value="high">Макс (10M)</option>
              <option value="medium">Среднее (4M)</option>
              <option value="low">720p (2M)</option>
            </select>
          </label>

          <label class="hud-select-wrap" title="Частота кадров">
            <select
              class="hud-select"
              :value="stream.fps"
              @change="onFpsChange"
            >
              <option :value="60">60 FPS</option>
              <option :value="30">30 FPS</option>
              <option :value="24">24 FPS</option>
              <option :value="15">15 FPS</option>
            </select>
          </label>

          <button v-if="monitorCount > 1" class="btn-monitor" @click="switchMonitor" title="Переключить монитор">
            <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
              <rect x="2" y="3" width="20" height="14" rx="2" ry="2"/>
              <line x1="8" y1="21" x2="16" y2="21"/>
              <line x1="12" y1="17" x2="12" y2="21"/>
            </svg>
            <span>Монитор {{ currentMonitorNumber }} / {{ monitorCount }}</span>
          </button>

          <button
            class="btn-monitor"
            :class="{ 'is-active': showRemoteCursor }"
            @click="showRemoteCursor = !showRemoteCursor"
            :title="showRemoteCursor ? 'Скрыть удалённый курсор' : 'Показать удалённый курсор'"
          >
            <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
              <path d="M4 4l7 17 2.5-7.5L21 11 4 4z"/>
            </svg>
          </button>

          <button class="btn-monitor" @click="toggleFullscreen" :title="isFullscreen ? 'Выйти из полноэкранного режима' : 'На весь экран'">
            <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
              <polyline v-if="!isFullscreen" points="15 3 21 3 21 9"/>
              <polyline v-if="!isFullscreen" points="9 21 3 21 3 15"/>
              <line v-if="!isFullscreen" x1="21" y1="3" x2="14" y2="10"/>
              <line v-if="!isFullscreen" x1="3" y1="21" x2="10" y2="14"/>
              <polyline v-else points="4 14 10 14 10 20"/>
              <polyline v-if="isFullscreen" points="20 10 14 10 14 4"/>
              <line v-if="isFullscreen" x1="14" y1="10" x2="21" y2="3"/>
              <line v-if="isFullscreen" x1="3" y1="21" x2="10" y2="14"/>
            </svg>
          </button>
        </template>

        <button
          class="btn-monitor btn-collapse"
          type="button"
          @click="toggleToolbarCollapse"
          :title="isToolbarCollapsed ? 'Развернуть панель' : 'Свернуть панель'"
        >
          <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round">
            <polyline v-if="isToolbarCollapsed" points="9 18 15 12 9 6" />
            <polyline v-else points="15 18 9 12 15 6" />
          </svg>
        </button>

        <button v-if="!isToolbarCollapsed" class="btn-exit" @click="returnToLogin" title="Завершить сессию">
          <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
            <line x1="18" y1="6" x2="6" y2="18"/>
            <line x1="6" y1="6" x2="18" y2="18"/>
          </svg>
        </button>
      </div>

      <div
        v-if="showStatsPopover && !isToolbarCollapsed && stream.pcOnline && stream.connected"
        class="stats-popover"
        :class="{ 'open-up': isPopoverUpward }"
      >
        <div class="stats-popover-header">
          <span>Статистика потока</span>
          <button type="button" class="stats-close" @click="showStatsPopover = false" title="Закрыть">×</button>
        </div>
        <div class="stats-grid">
          <span class="stats-k">FPS</span>
          <span class="stats-v">{{ liveMetrics.fps }} / {{ stream.fps }}</span>
          <span class="stats-k">Разрешение</span>
          <span class="stats-v">{{ stream.remoteWidth }}×{{ stream.remoteHeight }}</span>
          <span class="stats-k">Приём (видео)</span>
          <span class="stats-v">{{ liveMetrics.kbpsRx }} КБ/с</span>
          <span class="stats-k">Отдача (ввод)</span>
          <span class="stats-v">{{ liveMetrics.kbpsTx }} КБ/с</span>
          <span class="stats-k">Всего / сек</span>
          <span class="stats-v">{{ formattedBandwidth }} (~{{ liveMetrics.mbPerMin }} МБ/мин)</span>
          <span class="stats-k">За сессию</span>
          <span class="stats-v">{{ liveMetrics.sessionMB }} МБ</span>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { useAuthStore } from '../stores/auth'
import { useStreamStore, type StreamQuality } from '../stores/stream'

const router = useRouter()
const auth = useAuthStore()
const stream = useStreamStore()

const containerRef = ref<HTMLDivElement>()
const canvasRef = ref<HTMLCanvasElement>()
const isSupported = ref(typeof window !== 'undefined' && 'VideoDecoder' in window)
const isDisconnected = ref(false)
const currentMonitorNumber = ref(1)
const monitorCount = ref(1)
const isToolbarVisible = ref(false)
const isToolbarCollapsed = ref(
  typeof localStorage !== 'undefined' && localStorage.getItem('deskrift_toolbar_collapsed') === '1',
)
const isDraggingToolbar = ref(false)
const toolbarRef = ref<HTMLDivElement>()
const toolbarPos = ref<{ x: number; y: number } | null>(loadToolbarPos())
const isFullscreen = ref(false)
const videoAspectRatio = ref(16 / 9)
const showRemoteCursor = ref(true)
const remoteCursor = ref({ x: 0.5, y: 0.5, visible: false, css: 'default' })
const showStreamDiagnostic = ref(false)
const showStatsPopover = ref(false)
const isPopoverUpward = computed(() => {
  if (!toolbarPos.value || typeof window === 'undefined') return false
  return toolbarPos.value.y > window.innerHeight - 230
})
function toggleStatsPopover() {
  showStatsPopover.value = !showStatsPopover.value
  containerRef.value?.focus()
}
const stats = ref({ rxFrames: 0, rxKeys: 0, decodedFrames: 0, lastError: '' })
const liveMetrics = ref({
  fps: 0,
  kbpsTotal: 0,
  kbpsRx: 0,
  kbpsTx: 0,
  mbPerMin: '0.0',
  sessionMB: '0.0',
})
const formattedBandwidth = computed(() => {
  const kb = liveMetrics.value.kbpsTotal
  if (kb >= 1024) {
    return `${(kb / 1024).toFixed(1)} МБ/с`
  }
  return `${kb} КБ/с`
})

const MOVE_THROTTLE_MS = 8 // ~125 Hz coalescing, leading edge fires immediately

let ws: WebSocket | null = null
let decoder: any = null
let activeCodec = 'avc1.42002a'
let hwAccel: 'prefer-hardware' | 'no-preference' = 'prefer-hardware'
let consecutiveDecodeErrors = 0
let unmounted = false
let lastSentX = -1
let lastSentY = -1
let lastMoveSentAt = 0
let moveTimer: ReturnType<typeof setTimeout> | null = null
let pendingMouseMove: { x: number; y: number; sw: number; sh: number } | null = null
let hasKeyframe = false
let awaitingKeyframe = false
let lastKeyframeReqAt = 0
let diagTimer: ReturnType<typeof setTimeout> | null = null
let recoveryRetryTimer: ReturnType<typeof setTimeout> | null = null
let metricsTimer: ReturnType<typeof setInterval> | null = null
let rxBytesWindow = 0
let txBytesWindow = 0
let totalSessionBytes = 0
let fpsFramesWindow = 0
let metricsLastAt = performance.now()
let dragOffsetX = 0
let dragOffsetY = 0
let dragMoveHandler: ((e: PointerEvent) => void) | null = null
let dragEndHandler: ((e: PointerEvent) => void) | null = null

const pressedButtons = new Set<'left' | 'right' | 'middle'>()
const pressedKeys = new Map<string, number>()
const pendingMods = new Map<string, number>()
const DEFERRED_MOD_CODES = new Set(['AltLeft', 'AltRight', 'MetaLeft', 'MetaRight', 'OSLeft', 'OSRight'])
const MODIFIER_CODES = new Set([
  'ShiftLeft',
  'ShiftRight',
  'ControlLeft',
  'ControlRight',
  'AltLeft',
  'AltRight',
  'MetaLeft',
  'MetaRight',
  'OSLeft',
  'OSRight',
  'ContextMenu',
])

function sendWsJson(payload: Record<string, any>) {
  if (!ws || ws.readyState !== WebSocket.OPEN) return
  const raw = JSON.stringify(payload)
  txBytesWindow += raw.length
  totalSessionBytes += raw.length
  ws.send(raw)
}

function flushPendingMods() {
  if (pendingMods.size === 0 || !ws || ws.readyState !== WebSocket.OPEN || !stream.pcOnline) return
  for (const [code, key] of pendingMods) {
    if (!pressedKeys.has(code)) {
      pressedKeys.set(code, key)
      sendWsJson({ type: 'keydown', code, key })
    }
  }
  pendingMods.clear()
}

function resetMetrics() {
  rxBytesWindow = 0
  txBytesWindow = 0
  totalSessionBytes = 0
  fpsFramesWindow = 0
  metricsLastAt = performance.now()
  liveMetrics.value = {
    fps: 0,
    kbpsTotal: 0,
    kbpsRx: 0,
    kbpsTx: 0,
    mbPerMin: '0.0',
    sessionMB: '0.0',
  }
}

function loadToolbarPos(): { x: number; y: number } | null {
  if (typeof localStorage === 'undefined') return null
  try {
    const raw = localStorage.getItem('deskrift_toolbar_pos')
    if (!raw) return null
    const p = JSON.parse(raw)
    if (typeof p?.x === 'number' && typeof p?.y === 'number') {
      return { x: p.x, y: p.y }
    }
  } catch {}
  return null
}

const toolbarStyle = computed(() => {
  if (!toolbarPos.value) return undefined
  return {
    left: `${toolbarPos.value.x}px`,
    top: `${toolbarPos.value.y}px`,
    transform: 'none',
  }
})

function clampToolbarPos(x: number, y: number): { x: number; y: number } {
  const el = toolbarRef.value
  const w = el ? el.offsetWidth : 280
  const h = el ? el.offsetHeight : 38
  const maxX = Math.max(8, window.innerWidth - w - 8)
  const maxY = Math.max(8, window.innerHeight - h - 8)
  return {
    x: Math.round(Math.max(8, Math.min(maxX, x))),
    y: Math.round(Math.max(8, Math.min(maxY, y))),
  }
}

function onViewportResize() {
  if (toolbarPos.value) {
    toolbarPos.value = clampToolbarPos(toolbarPos.value.x, toolbarPos.value.y)
  }
}

function startToolbarDrag(e: PointerEvent) {
  const el = toolbarRef.value
  if (!el) return
  const rect = el.getBoundingClientRect()
  isDraggingToolbar.value = true
  dragOffsetX = e.clientX - rect.left
  dragOffsetY = e.clientY - rect.top

  const move = (ev: PointerEvent) => {
    toolbarPos.value = clampToolbarPos(ev.clientX - dragOffsetX, ev.clientY - dragOffsetY)
  }
  const stop = () => {
    isDraggingToolbar.value = false
    if (toolbarPos.value && typeof localStorage !== 'undefined') {
      localStorage.setItem('deskrift_toolbar_pos', JSON.stringify(toolbarPos.value))
    }
    window.removeEventListener('pointermove', move)
    window.removeEventListener('pointerup', stop)
    window.removeEventListener('pointercancel', stop)
    dragMoveHandler = null
    dragEndHandler = null
  }
  dragMoveHandler = move
  dragEndHandler = stop
  window.addEventListener('pointermove', move)
  window.addEventListener('pointerup', stop)
  window.addEventListener('pointercancel', stop)
}

function toggleToolbarCollapse() {
  isToolbarCollapsed.value = !isToolbarCollapsed.value
  if (typeof localStorage !== 'undefined') {
    localStorage.setItem('deskrift_toolbar_collapsed', isToolbarCollapsed.value ? '1' : '0')
  }
  if (toolbarPos.value) {
    nextTick(() => {
      if (toolbarPos.value) {
        toolbarPos.value = clampToolbarPos(toolbarPos.value.x, toolbarPos.value.y)
      }
    })
  }
}

function sendStreamProfile() {
  if (!ws || ws.readyState !== WebSocket.OPEN || !stream.pcOnline) return
  sendWsJson({
    type: 'set_quality',
    quality: stream.quality,
    fps: stream.fps,
  })
}

function onQualityChange(e: Event) {
  const target = e.target as HTMLSelectElement
  const val = target.value as StreamQuality
  stream.setQuality(val)
  sendStreamProfile()
  containerRef.value?.focus()
}

function onFpsChange(e: Event) {
  const target = e.target as HTMLSelectElement
  stream.setFPS(Number(target.value))
  sendStreamProfile()
  containerRef.value?.focus()
}

async function getSupportedH264Codec(): Promise<string> {
  const candidates = [
    'avc1.42002a',
    'avc1.42e02a',
    'avc1.42c02a',
    'avc1.42c028',
    'avc1.42001f',
    'avc1.42e01f',
    'avc1.42c033',
  ]
  if (typeof VideoDecoder !== 'undefined' && 'isConfigSupported' in VideoDecoder) {
    for (const codec of candidates) {
      try {
        const res = await (VideoDecoder as any).isConfigSupported({
          codec,
          hardwareAcceleration: 'prefer-hardware',
          optimizeForLatency: true,
        })
        if (res && res.supported) {
          return codec
        }
      } catch {}
    }
  }
  return 'avc1.42002a'
}

function requestKeyframe() {
  const now = performance.now()
  if (now - lastKeyframeReqAt < 500) return
  if (ws && ws.readyState === WebSocket.OPEN && stream.pcOnline) {
    lastKeyframeReqAt = now
    sendWsJson({ type: 'request_keyframe' })
  }
}

function flushPendingMouseMove() {
  if (!pendingMouseMove || !ws || ws.readyState !== WebSocket.OPEN || !stream.pcOnline) {
    pendingMouseMove = null
    return
  }
  const { x, y, sw, sh } = pendingMouseMove
  pendingMouseMove = null
  lastSentX = x
  lastSentY = y
  lastMoveSentAt = performance.now()
  sendWsJson({ type: 'mousemove', x, y, sw, sh })
}

function sendMouseEvent(type: 'mousemove' | 'mousedown' | 'mouseup', e: MouseEvent, button?: 'left' | 'right' | 'middle') {
  if (!ws || ws.readyState !== WebSocket.OPEN || !stream.pcOnline) return
  const canvas = canvasRef.value
  if (!canvas) return

  const rect = canvas.getBoundingClientRect()
  if (rect.width === 0 || rect.height === 0) return

  const xRatio = Math.max(0, Math.min(1, (e.clientX - rect.left) / rect.width))
  const yRatio = Math.max(0, Math.min(1, (e.clientY - rect.top) / rect.height))
  const sw = canvas.width
  const sh = canvas.height
  const x = Math.round(xRatio * sw)
  const y = Math.round(yRatio * sh)

  if (type === 'mousemove') {
    if (x === lastSentX && y === lastSentY) return
    pendingMouseMove = { x, y, sw, sh }
    const elapsed = performance.now() - lastMoveSentAt
    if (elapsed >= MOVE_THROTTLE_MS && moveTimer === null) {
      flushPendingMouseMove()
    } else if (moveTimer === null) {
      moveTimer = setTimeout(() => {
        moveTimer = null
        flushPendingMouseMove()
      }, Math.max(1, MOVE_THROTTLE_MS - elapsed))
    }
    return
  }

  if (moveTimer !== null) {
    clearTimeout(moveTimer)
    moveTimer = null
  }
  pendingMouseMove = null
  lastSentX = x
  lastSentY = y
  lastMoveSentAt = performance.now()

  const payload: Record<string, any> = { type, x, y, sw, sh }
  if (button) {
    payload.button = button
  }
  sendWsJson(payload)
}

function pointerButtonName(e: PointerEvent): 'left' | 'right' | 'middle' {
  if (e.button === 2) return 'right'
  if (e.button === 1) return 'middle'
  return 'left'
}

function onPointerDown(e: PointerEvent) {
  if (e.button < 0 || e.button > 2) return
  e.preventDefault()
  containerRef.value?.focus()
  flushPendingMods()
  const button = pointerButtonName(e)
  pressedButtons.add(button)
  sendMouseEvent('mousedown', e, button)
}

function onPointerMove(e: PointerEvent) {
  if (!document.hasFocus() || document.hidden) return
  sendMouseEvent('mousemove', e)
}

function onPointerUp(e: PointerEvent) {
  if (e.button < 0 || e.button > 2) return
  e.preventDefault()
  const button = pointerButtonName(e)
  pressedButtons.delete(button)
  sendMouseEvent('mouseup', e, button)
}

function onPointerCancel() {
  if (moveTimer !== null) {
    clearTimeout(moveTimer)
    moveTimer = null
  }
  pendingMouseMove = null
  if (ws && ws.readyState === WebSocket.OPEN && stream.pcOnline) {
    for (const button of pressedButtons) {
      sendWsJson({ type: 'mouseup', button })
    }
  }
  pressedButtons.clear()
}

function onGlobalPointerUp(e: PointerEvent) {
  if (pressedButtons.size === 0 || e.target === canvasRef.value) return
  if (e.button < 0 || e.button > 2) return
  const button = pointerButtonName(e)
  if (pressedButtons.delete(button) && ws && ws.readyState === WebSocket.OPEN && stream.pcOnline) {
    sendWsJson({ type: 'mouseup', button })
  }
}

function onWindowBlur() {
  pendingMods.clear()
  if (moveTimer !== null) {
    clearTimeout(moveTimer)
    moveTimer = null
  }
  pendingMouseMove = null
  if (ws && ws.readyState === WebSocket.OPEN && stream.pcOnline) {
    for (const button of pressedButtons) {
      sendWsJson({ type: 'mouseup', button })
    }
    for (const [code, key] of pressedKeys) {
      sendWsJson({ type: 'keyup', code, key })
    }
  }
  pressedButtons.clear()
  pressedKeys.clear()
}

function onVisibilityChange() {
  if (document.hidden) {
    onWindowBlur()
  }
}

function onWheel(e: WheelEvent) {
  if (!ws || ws.readyState !== WebSocket.OPEN || !stream.pcOnline) return
  if (!document.hasFocus() || document.hidden) return
  flushPendingMods()
  const scale = e.deltaMode === 1 ? 40 : e.deltaMode === 2 ? 400 : 1
  const rawY = -e.deltaY * scale
  const rawX = e.deltaX * scale
  let delta = Math.round((rawY / 100) * 120)
  if (rawY !== 0 && delta === 0) delta = rawY > 0 ? 30 : -30
  let deltaX = Math.round((rawX / 100) * 120)
  if (rawX !== 0 && deltaX === 0) deltaX = rawX > 0 ? 30 : -30
  if (delta !== 0 || deltaX !== 0) {
    sendWsJson({ type: 'wheel', delta, deltaX })
  }
}

const SUPPRESS_CODES = new Set([
  'AltLeft',
  'AltRight',
  'MetaLeft',
  'MetaRight',
  'OSLeft',
  'OSRight',
  'Tab',
  'ContextMenu',
])

function shouldSuppressKey(e: KeyboardEvent): boolean {
  if (SUPPRESS_CODES.has(e.code) || /^F\d{1,2}$/.test(e.code)) {
    return true
  }
  if (e.ctrlKey && (e.code === 'KeyW' || e.code === 'KeyT' || e.code === 'KeyN' || e.code === 'KeyR' || e.code === 'KeyL')) {
    return true
  }
  return false
}

function onKeyDown(e: KeyboardEvent) {
  if (!ws || ws.readyState !== WebSocket.OPEN || !stream.pcOnline) return
  if (!document.hasFocus() || document.hidden) return

  // Ignore OS window-switcher combos before focus leaves the browser window.
  if ((e.altKey || e.metaKey) && e.code === 'Tab') {
    e.preventDefault()
    pendingMods.clear()
    return
  }

  // Ctrl+Shift+V (layout-independent via e.code) -> paste local clipboard to remote PC
  if (e.ctrlKey && e.shiftKey && e.code === 'KeyV') {
    e.preventDefault()
    flushPendingMods()
    navigator.clipboard.readText().then((text) => {
      if (text && ws && ws.readyState === WebSocket.OPEN) {
        sendWsJson({ type: 'clipboard', text })
      }
    }).catch(() => {})
    return
  }

  if (shouldSuppressKey(e)) {
    e.preventDefault()
  }

  // Defer standalone Alt/Win ONLY when no other key/button is held (e.g. start of Alt+Tab).
  // If Shift/Ctrl is already pressed (such as Shift+Alt language switch), send Alt immediately.
  if (DEFERRED_MOD_CODES.has(e.code) && pressedKeys.size === 0 && pressedButtons.size === 0) {
    if (!e.repeat && !pressedKeys.has(e.code)) {
      pendingMods.set(e.code, e.keyCode)
    }
    return
  }

  flushPendingMods()
  pressedKeys.set(e.code, e.keyCode)
  sendWsJson({ type: 'keydown', code: e.code, key: e.keyCode })
}

function onKeyUp(e: KeyboardEvent) {
  if (!ws || ws.readyState !== WebSocket.OPEN || !stream.pcOnline) return
  if (shouldSuppressKey(e)) {
    e.preventDefault()
  }

  if (pendingMods.has(e.code)) {
    const key = pendingMods.get(e.code)!
    pendingMods.delete(e.code)
    if (document.hasFocus() && !document.hidden) {
      sendWsJson({ type: 'keydown', code: e.code, key })
      sendWsJson({ type: 'keyup', code: e.code, key })
    }
    return
  }

  flushPendingMods()

  // Never forward stray modifier keyups (especially ContextMenu VK_APPS) we never pressed.
  if (MODIFIER_CODES.has(e.code) && !pressedKeys.has(e.code)) {
    return
  }
  pressedKeys.delete(e.code)
  sendWsJson({ type: 'keyup', code: e.code, key: e.keyCode })
}

async function toggleFullscreen() {
  const el = containerRef.value
  if (!el) return
  try {
    if (!document.fullscreenElement) {
      await el.requestFullscreen()
      const navAny = navigator as any
      if (navAny.keyboard && typeof navAny.keyboard.lock === 'function') {
        await navAny.keyboard.lock().catch(() => {})
      }
    } else {
      await document.exitFullscreen()
    }
  } catch {}
}

function onFullscreenChange() {
  isFullscreen.value = !!document.fullscreenElement
  if (!isFullscreen.value) {
    const navAny = navigator as any
    if (navAny.keyboard && typeof navAny.keyboard.unlock === 'function') {
      try { navAny.keyboard.unlock() } catch {}
    }
  }
  containerRef.value?.focus()
}

function switchMonitor() {
  if (!ws || ws.readyState !== WebSocket.OPEN || !stream.pcOnline) return
  hasKeyframe = false
  awaitingKeyframe = true
  sendWsJson({ type: 'switch_monitor' })
}

function returnToLogin() {
  isDisconnected.value = false
  auth.logout()
  stream.reset()
  router.push('/')
}

onMounted(async () => {
  if (!auth.token) {
    router.push('/')
    return
  }

  if (!isSupported.value) {
    return
  }

  window.addEventListener('blur', onWindowBlur)
  window.addEventListener('pointerup', onGlobalPointerUp)
  window.addEventListener('resize', onViewportResize)
  document.addEventListener('fullscreenchange', onFullscreenChange)
  document.addEventListener('visibilitychange', onVisibilityChange)

  metricsLastAt = performance.now()
  metricsTimer = setInterval(() => {
    const now = performance.now()
    const dtSec = Math.max(0.2, (now - metricsLastAt) / 1000)
    const rxKB = Math.round(rxBytesWindow / 1024 / dtSec)
    const txKB = Math.round(txBytesWindow / 1024 / dtSec)
    const totalKB = Math.round((rxBytesWindow + txBytesWindow) / 1024 / dtSec)
    const mbPerMin = (((rxBytesWindow + txBytesWindow) / dtSec) * 60 / (1024 * 1024)).toFixed(1)
    liveMetrics.value = {
      fps: Math.round(fpsFramesWindow / dtSec),
      kbpsTotal: totalKB,
      kbpsRx: rxKB,
      kbpsTx: txKB,
      mbPerMin,
      sessionMB: (totalSessionBytes / (1024 * 1024)).toFixed(1),
    }
    rxBytesWindow = 0
    txBytesWindow = 0
    fpsFramesWindow = 0
    metricsLastAt = now
  }, 1000)

  if (toolbarPos.value) {
    toolbarPos.value = clampToolbarPos(toolbarPos.value.x, toolbarPos.value.y)
  }

  const canvas = canvasRef.value!
  const isChromium = typeof window !== 'undefined' && 'chrome' in window
  const ctx = (isChromium
    ? canvas.getContext('2d', { alpha: false, desynchronized: true })
    : canvas.getContext('2d', { alpha: false })) || canvas.getContext('2d', { alpha: false })!

  activeCodec = await getSupportedH264Codec()
  if (unmounted) return

  let lastMonitorW = 0
  let lastMonitorH = 0
  let lastVideoW = 0
  let lastVideoH = 0

  function scheduleDiagCheck() {
    if (diagTimer !== null) clearTimeout(diagTimer)
    if (recoveryRetryTimer !== null) clearTimeout(recoveryRetryTimer)
    recoveryRetryTimer = setTimeout(() => {
      if (!unmounted && stream.pcOnline && stats.value.decodedFrames === 0) {
        requestKeyframe()
      }
    }, 1200)
    diagTimer = setTimeout(() => {
      if (!unmounted && stream.pcOnline && stats.value.decodedFrames === 0) {
        showStreamDiagnostic.value = true
      }
    }, 3500)
  }

  function makeDecoder(codecStr: string) {
    const d: any = new VideoDecoder({
      output(frame: VideoFrame) {
        consecutiveDecodeErrors = 0
        stats.value.decodedFrames++
        fpsFramesWindow++
        stats.value.lastError = ''
        showStreamDiagnostic.value = false
        const w = frame.displayWidth || frame.codedWidth
        const h = frame.displayHeight || frame.codedHeight
        if (w > 0 && h > 0) {
          if (canvas.width !== w || canvas.height !== h) {
            canvas.width = w
            canvas.height = h
            stream.remoteWidth = w
            stream.remoteHeight = h
            videoAspectRatio.value = w / h
          }
        }
        ctx.drawImage(frame, 0, 0, canvas.width, canvas.height)
        frame.close()
      },
      error(e: DOMException) {
        console.error('WebCodecs VideoDecoder error:', e)
        if (unmounted || decoder !== d) return
        stats.value.lastError = `${e.name || 'DecodeError'}: ${e.message || 'unknown'}`
        if (stats.value.decodedFrames === 0) {
          showStreamDiagnostic.value = true
        }
        consecutiveDecodeErrors++
        if (consecutiveDecodeErrors >= 1 && hwAccel === 'prefer-hardware') {
          hwAccel = 'no-preference'
        }
        hasKeyframe = false
        awaitingKeyframe = true
        try { d.close() } catch {}
        decoder = makeDecoder(activeCodec)
        requestKeyframe()
      },
    })
    d.configure({
      codec: codecStr,
      hardwareAcceleration: hwAccel,
      optimizeForLatency: true,
    })
    return d
  }

  function resetDecoder(codecStr = activeCodec) {
    hasKeyframe = false
    awaitingKeyframe = true
    if (decoder) {
      try { decoder.close() } catch {}
    }
    decoder = makeDecoder(codecStr)
  }

  decoder = makeDecoder(activeCodec)

  const protocol = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
  const wsUrl = `${protocol}//${window.location.host}/ws/browser?token=${encodeURIComponent(auth.token)}`

  const socket = new WebSocket(wsUrl)
  socket.binaryType = 'arraybuffer'
  ws = socket

  socket.onopen = () => {
    if (unmounted) {
      socket.close()
      return
    }
    stream.connected = true
    isDisconnected.value = false
  }

  socket.onclose = (ev) => {
    if (unmounted) return
    stream.connected = false
    stream.pcOnline = false
    isDisconnected.value = true
    hasKeyframe = false
    // Backend revokes single-use WS token on disconnect; clear stale local token
    // so reloading doesn't loop back to /stream with an invalid token.
    if (ev.code === 4001 || ev.code === 4003 || auth.token) {
      auth.logout()
    }
  }

  socket.onerror = () => {
    if (unmounted) return
    stream.connected = false
    stream.pcOnline = false
    isDisconnected.value = true
    hasKeyframe = false
  }

  socket.onmessage = (event) => {
    if (unmounted) return

    if (typeof event.data === 'string') {
      rxBytesWindow += event.data.length
      totalSessionBytes += event.data.length
      try {
        const msg = JSON.parse(event.data)
        if (msg.type === 'pc_status') {
          stream.pcOnline = !!msg.online
          stats.value.rxFrames = 0
          stats.value.rxKeys = 0
          stats.value.decodedFrames = 0
          stats.value.lastError = ''
          lastMonitorW = 0
          lastMonitorH = 0
          lastVideoW = 0
          lastVideoH = 0
          showStreamDiagnostic.value = false
          remoteCursor.value = { x: 0.5, y: 0.5, visible: false, css: 'default' }
          if (canvas) {
            canvas.style.cursor = 'default'
          }
          resetMetrics()
          resetDecoder(activeCodec)
          if (msg.online) {
            sendStreamProfile()
            scheduleDiagCheck()
          }
        } else if (msg.type === 'monitor_info') {
          if (typeof msg.current === 'number') currentMonitorNumber.value = msg.current
          if (typeof msg.count === 'number') monitorCount.value = msg.count
          if (typeof msg.width === 'number' && typeof msg.height === 'number' && msg.width > 0 && msg.height > 0) {
            if (lastMonitorW > 0 && (msg.width !== lastMonitorW || msg.height !== lastMonitorH)) {
              stats.value.decodedFrames = 0
              resetDecoder(activeCodec)
              scheduleDiagCheck()
            }
            lastMonitorW = msg.width
            lastMonitorH = msg.height
            stream.remoteWidth = msg.width
            stream.remoteHeight = msg.height
            videoAspectRatio.value = msg.width / msg.height
          }
        } else if (msg.type === 'video_config' && typeof msg.codec === 'string' && msg.codec) {
          const targetCodec = msg.codec
          const vW = typeof msg.width === 'number' ? msg.width : 0
          const vH = typeof msg.height === 'number' ? msg.height : 0
          const dimChanged = vW > 0 && vH > 0 && lastVideoW > 0 && (vW !== lastVideoW || vH !== lastVideoH)
          if (vW > 0 && vH > 0) {
            lastVideoW = vW
            lastVideoH = vH
          }
          // Reset decoder when codec level increases or stream resolution changes so browser
          // switches smoothly across agents / Sandbox window resizes without stale DPB state.
          const targetLevel = parseInt(targetCodec.slice(-2), 16) || 0
          const activeLevel = parseInt(activeCodec.slice(-2), 16) || 0
          if (targetLevel > activeLevel && typeof VideoDecoder !== 'undefined' && 'isConfigSupported' in VideoDecoder) {
            ;(VideoDecoder as any).isConfigSupported({
              codec: targetCodec,
              hardwareAcceleration: hwAccel,
              optimizeForLatency: true,
            }).then((sup: any) => {
              if (!unmounted && sup && sup.supported && (targetCodec !== activeCodec || dimChanged)) {
                activeCodec = targetCodec
                resetDecoder(activeCodec)
              }
            }).catch(() => {})
          } else if (dimChanged) {
            resetDecoder(activeCodec)
          }
        } else if (msg.type === 'v_probe' && typeof msg.id === 'number') {
          sendWsJson({
            type: 'v_ack',
            id: msg.id,
            q: decoder ? decoder.decodeQueueSize : 0,
          })
        } else if (msg.type === 'cursor') {
          const rawCss = typeof msg.css === 'string' ? msg.css : 'default'
          const safeLocalCss = rawCss && rawCss !== 'none' ? rawCss : 'default'
          if (canvas) {
            canvas.style.cursor = safeLocalCss
          }
          remoteCursor.value.css = safeLocalCss
          if (typeof msg.x === 'number' && typeof msg.y === 'number') {
            remoteCursor.value.x = Math.max(0, Math.min(1, msg.x))
            remoteCursor.value.y = Math.max(0, Math.min(1, msg.y))
          }
          if (typeof msg.visible === 'boolean') {
            remoteCursor.value.visible = msg.visible
          }
        }
      } catch (err) {
        console.error('Failed to parse control message:', err)
      }
      return
    }

    if (event.data instanceof ArrayBuffer) {
      rxBytesWindow += event.data.byteLength
      totalSessionBytes += event.data.byteLength
      if (!decoder || decoder.state !== 'configured') {
        resetDecoder(activeCodec)
      }
      try {
        const u8 = new Uint8Array(event.data)
        if (u8.length < 2) return

        const isKey = u8[0] === 1
        stats.value.rxFrames++
        if (isKey) stats.value.rxKeys++

        // Keep decoder queue ultra-tight once decoding has started so frames cannot lag behind.
        const queueLimit = stats.value.decodedFrames > 0 ? 4 : 24
        if (decoder.decodeQueueSize > queueLimit) {
          if (isKey) {
            resetDecoder(activeCodec)
          } else {
            if (!awaitingKeyframe) {
              resetDecoder(activeCodec)
              if (stats.value.decodedFrames > 0) {
                requestKeyframe()
              }
            }
            return
          }
        }

        if (!hasKeyframe || awaitingKeyframe) {
          if (!isKey) return
          hasKeyframe = true
          awaitingKeyframe = false
        }

        const chunkData = event.data.slice(1)
        const chunk = new EncodedVideoChunk({
          type: isKey ? 'key' : 'delta',
          timestamp: performance.now() * 1000,
          data: chunkData,
        })
        decoder.decode(chunk)
      } catch (err: any) {
        console.error('Decode error:', err)
        stats.value.lastError = err?.message || String(err)
        if (stats.value.decodedFrames === 0) showStreamDiagnostic.value = true
        resetDecoder(activeCodec)
        requestKeyframe()
      }
    }
  }
})

onUnmounted(() => {
  unmounted = true
  window.removeEventListener('blur', onWindowBlur)
  window.removeEventListener('pointerup', onGlobalPointerUp)
  window.removeEventListener('resize', onViewportResize)
  document.removeEventListener('fullscreenchange', onFullscreenChange)
  document.removeEventListener('visibilitychange', onVisibilityChange)
  if (metricsTimer !== null) {
    clearInterval(metricsTimer)
    metricsTimer = null
  }
  if (dragMoveHandler) window.removeEventListener('pointermove', dragMoveHandler)
  if (dragEndHandler) {
    window.removeEventListener('pointerup', dragEndHandler)
    window.removeEventListener('pointercancel', dragEndHandler)
  }
  if (moveTimer !== null) {
    clearTimeout(moveTimer)
    moveTimer = null
  }
  if (diagTimer !== null) {
    clearTimeout(diagTimer)
    diagTimer = null
  }
  if (recoveryRetryTimer !== null) {
    clearTimeout(recoveryRetryTimer)
    recoveryRetryTimer = null
  }
  if (ws) {
    ws.close()
    ws = null
  }
  if (decoder) {
    try {
      decoder.close()
    } catch {}
    decoder = null
  }
  stream.reset()
})
</script>

<style scoped>
.stream-container {
  position: relative;
  width: 100vw;
  height: 100vh;
  overflow: hidden;
  background: #000;
  display: flex;
  align-items: center;
  justify-content: center;
  outline: none;
  font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
}

.canvas-wrapper {
  display: flex;
  align-items: center;
  justify-content: center;
  width: 100vw;
  height: 100vh;
}

.canvas-stage {
  position: relative;
  width: min(100vw, calc(100vh * var(--video-ar, 1.7777778)));
  height: min(100vh, calc(100vw / var(--video-ar, 1.7777778)));
}

.stream-canvas {
  width: 100%;
  height: 100%;
  cursor: default;
  display: block;
}

.remote-cursor {
  position: absolute;
  pointer-events: none;
  user-select: none;
  z-index: 10;
  margin-left: -1px;
  margin-top: -1px;
  filter: drop-shadow(0 1px 2px rgba(0, 0, 0, 0.55));
}

.remote-cursor.is-centered {
  margin-left: 0;
  margin-top: 0;
  transform: translate(-50%, -50%);
}

.remote-cursor.is-hand {
  margin-left: -7px;
  margin-top: -2px;
}

.overlay {
  position: absolute;
  inset: 0;
  display: flex;
  align-items: center;
  justify-content: center;
  background: rgba(9, 9, 11, 0.88);
  backdrop-filter: blur(10px);
  z-index: 20;
}

.overlay-card {
  background: #121215;
  border: 1px solid #27272a;
  border-radius: 12px;
  padding: 2.25rem 2rem;
  text-align: center;
  max-width: 360px;
  box-shadow: 0 10px 30px rgba(0, 0, 0, 0.6);
  display: flex;
  flex-direction: column;
  align-items: center;
}

.overlay-icon {
  width: 48px;
  height: 48px;
  border-radius: 10px;
  background-color: #18181b;
  border: 1px solid #27272a;
  color: #a1a1aa;
  display: flex;
  align-items: center;
  justify-content: center;
  margin-bottom: 1.25rem;
}

.overlay-icon.icon-danger {
  color: #ef4444;
  background-color: rgba(239, 68, 68, 0.1);
  border-color: rgba(239, 68, 68, 0.2);
}

.overlay-card h2 {
  font-size: 1.25rem;
  font-weight: 600;
  color: #fafafa;
  margin-bottom: 0.35rem;
}

.overlay-card p {
  color: #71717a;
  font-size: 0.85rem;
  margin-bottom: 1.5rem;
  line-height: 1.4;
}

.hint-block {
  display: flex;
  flex-direction: column;
  gap: 0.35rem;
  background-color: #18181b;
  border: 1px solid #27272a;
  border-radius: 8px;
  padding: 0.75rem 1rem;
  font-size: 0.78rem;
  color: #a1a1aa;
  text-align: left;
  margin-bottom: 1.25rem;
  line-height: 1.4;
}

.hint-block code {
  color: #fafafa;
  background: #27272a;
  padding: 0.1rem 0.3rem;
  border-radius: 4px;
}

.btn-action {
  background: #fafafa;
  color: #09090b;
  border: 1px solid #fafafa;
  padding: 0.65rem 1.25rem;
  font-size: 0.85rem;
  font-weight: 500;
  border-radius: 8px;
  cursor: pointer;
  transition: background-color 0.15s ease;
}

.btn-action:hover {
  background: #e4e4e7;
}

.toolbar-dock {
  position: absolute;
  top: 10px;
  left: 50%;
  transform: translateX(-50%);
  z-index: 30;
  pointer-events: auto;
  user-select: none;
  -webkit-user-select: none;
}

.toolbar {
  display: flex;
  align-items: center;
  gap: 0.4rem;
  background: rgba(18, 18, 21, 0.86);
  backdrop-filter: blur(8px);
  border: 1px solid #27272a;
  border-radius: 8px;
  padding: 0.3rem 0.55rem;
  opacity: 0.3;
  transition: opacity 0.18s ease;
  pointer-events: auto;
  user-select: none;
  -webkit-user-select: none;
}

.toolbar:hover,
.toolbar:focus-within,
.toolbar.visible {
  opacity: 1;
}

.drag-handle {
  background: transparent;
  border: none;
  color: #71717a;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 0.15rem 0.2rem;
  cursor: grab;
  border-radius: 4px;
}

.drag-handle:hover {
  color: #d4d4d8;
}

.toolbar-dock.dragging .drag-handle {
  cursor: grabbing;
  color: #ffffff;
}

.hud-select-wrap {
  display: inline-flex;
  align-items: center;
}

.hud-select {
  background: rgba(39, 39, 42, 0.75);
  border: 1px solid #3f3f46;
  color: #e4e4e7;
  font-size: 0.72rem;
  font-weight: 500;
  padding: 0.22rem 0.4rem;
  border-radius: 6px;
  cursor: pointer;
  outline: none;
}

.hud-select:hover,
.hud-select:focus {
  border-color: #71717a;
  background: #27272a;
}

.btn-collapse {
  padding: 0.22rem 0.35rem;
}

.status-dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: #71717a;
}

.status-dot.online {
  background: #22c55e;
}

.status-label {
  font-size: 0.75rem;
  color: #a1a1aa;
  font-weight: 500;
}

.hud-metrics-btn {
  font-size: 0.72rem;
  color: #e4e4e7;
  background: rgba(39, 39, 42, 0.55);
  border: 1px solid #3f3f46;
  border-radius: 6px;
  padding: 0.2rem 0.5rem;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
  cursor: pointer;
  transition: all 0.15s ease;
}

.hud-metrics-btn:hover {
  background: #3f3f46;
  color: #ffffff;
}

.hud-metrics-btn.is-active {
  border-color: #0284c7;
  background: rgba(2, 132, 199, 0.2);
  color: #e0f2fe;
}

.stats-popover {
  position: absolute;
  top: calc(100% + 6px);
  left: 0;
  min-width: 245px;
  background: rgba(18, 18, 21, 0.96);
  backdrop-filter: blur(10px);
  border: 1px solid #3f3f46;
  border-radius: 8px;
  padding: 0.55rem 0.7rem;
  box-shadow: 0 12px 28px rgba(0, 0, 0, 0.55);
  font-variant-numeric: tabular-nums;
}

.stats-popover.open-up {
  top: auto;
  bottom: calc(100% + 6px);
}

.stats-popover-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  font-size: 0.75rem;
  font-weight: 600;
  color: #fafafa;
  margin-bottom: 0.45rem;
  padding-bottom: 0.35rem;
  border-bottom: 1px solid #27272a;
}

.stats-close {
  background: transparent;
  border: none;
  color: #a1a1aa;
  cursor: pointer;
  font-size: 1rem;
  line-height: 1;
  padding: 0 0.2rem;
}

.stats-close:hover {
  color: #ffffff;
}

.stats-grid {
  display: grid;
  grid-template-columns: auto 1fr;
  gap: 0.25rem 0.85rem;
  font-size: 0.72rem;
}

.stats-k {
  color: #a1a1aa;
}

.stats-v {
  color: #f4f4f5;
  text-align: right;
  font-weight: 500;
}

.btn-monitor {
  background: rgba(39, 39, 42, 0.6);
  border: 1px solid #3f3f46;
  color: #d4d4d8;
  display: flex;
  align-items: center;
  gap: 0.35rem;
  cursor: pointer;
  padding: 0.25rem 0.55rem;
  border-radius: 6px;
  font-size: 0.75rem;
  font-weight: 500;
  transition: all 0.15s ease;
}

.btn-monitor:hover {
  background: #3f3f46;
  color: #ffffff;
}

.btn-monitor.is-active {
  border-color: #0284c7;
  color: #e0f2fe;
}

.btn-exit {
  background: transparent;
  border: none;
  color: #71717a;
  display: flex;
  align-items: center;
  justify-content: center;
  cursor: pointer;
  margin-left: 0.25rem;
  padding: 0.2rem;
  border-radius: 4px;
  transition: color 0.15s ease;
}

.btn-exit:hover {
  color: #fafafa;
}

.diag-pill {
  position: absolute;
  bottom: 1rem;
  left: 50%;
  transform: translateX(-50%);
  z-index: 25;
  display: flex;
  align-items: center;
  gap: 0.45rem;
  background: rgba(18, 18, 21, 0.9);
  border: 1px solid #3f3f46;
  border-radius: 8px;
  padding: 0.4rem 0.75rem;
  font-size: 0.75rem;
  color: #d4d4d8;
  pointer-events: none;
}

.diag-err {
  color: #f87171;
}
</style>
