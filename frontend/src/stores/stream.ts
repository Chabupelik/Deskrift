import { defineStore } from 'pinia'
import { ref } from 'vue'

export type StreamQuality = 'high' | 'medium' | 'low'

const QUALITY_KEY = 'deskrift_quality'
const FPS_KEY = 'deskrift_fps'
const ALLOWED_FPS = [60, 30, 24, 15] as const

function loadInitialQuality(): StreamQuality {
  if (typeof localStorage === 'undefined') return 'high'
  const raw = localStorage.getItem(QUALITY_KEY)
  if (raw === 'high' || raw === 'medium' || raw === 'low') return raw
  return 'high'
}

function loadInitialFPS(): number {
  if (typeof localStorage === 'undefined') return 60
  const raw = Number(localStorage.getItem(FPS_KEY))
  return (ALLOWED_FPS as readonly number[]).includes(raw) ? raw : 60
}

export const useStreamStore = defineStore('stream', () => {
  const connected = ref(false)
  const pcOnline = ref(false)
  const remoteWidth = ref(1920)
  const remoteHeight = ref(1080)
  const quality = ref<StreamQuality>(loadInitialQuality())
  const fps = ref<number>(loadInitialFPS())

  function setQuality(q: StreamQuality) {
    quality.value = q
    if (typeof localStorage !== 'undefined') {
      localStorage.setItem(QUALITY_KEY, q)
    }
  }

  function setFPS(nextFps: number) {
    if (!(ALLOWED_FPS as readonly number[]).includes(nextFps)) return
    fps.value = nextFps
    if (typeof localStorage !== 'undefined') {
      localStorage.setItem(FPS_KEY, String(nextFps))
    }
  }

  function reset() {
    connected.value = false
    pcOnline.value = false
  }

  return {
    connected,
    pcOnline,
    remoteWidth,
    remoteHeight,
    quality,
    fps,
    setQuality,
    setFPS,
    reset,
  }
})
