export {}

declare global {
  interface Window {
    go: Record<string, any>
    runtime: Record<string, any>
  }
}
