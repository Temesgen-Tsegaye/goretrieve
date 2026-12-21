export const DEFAULT_PROJECT_ID = "default";
const ACTIVE_PROJECT_KEY = "goretrieve.activeProjectId";

export function getActiveProjectId(): string {
  if (typeof window === "undefined") return DEFAULT_PROJECT_ID;
  try {
    const value = window.localStorage.getItem(ACTIVE_PROJECT_KEY);
    return value && value.trim() ? value.trim() : DEFAULT_PROJECT_ID;
  } catch {
    return DEFAULT_PROJECT_ID;
  }
}

export function setActiveProjectId(id: string) {
  if (typeof window === "undefined") return;
  const normalized = id.trim() || DEFAULT_PROJECT_ID;
  try {
    window.localStorage.setItem(ACTIVE_PROJECT_KEY, normalized);
  } catch {
    // Ignore storage failures (private mode); the in-memory selector still updates.
  }
  window.dispatchEvent(new CustomEvent("goretrieve-project-change", { detail: normalized }));
}
