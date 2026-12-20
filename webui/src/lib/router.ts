import { useCallback, useEffect, useState } from "react";
import type { NavSection } from "@/views/overview-view";

export interface AppRoute {
  section: NavSection;
  subtab: string;
}

export const SECTION_SUBTABS: Record<NavSection, readonly string[]> = {
  overview: [],
  pxe: ["queue", "config", "postinstall", "images"],
  windows: ["online", "lanscan", "uploads", "scripts"],
  system: ["network", "security", "logs"],
};

export const DEFAULT_SUBTABS: Record<NavSection, string> = {
  overview: "",
  pxe: "queue",
  windows: "online",
  system: "network",
};

const VALID_SECTIONS = new Set<string>(Object.keys(SECTION_SUBTABS));

export function parseRoute(pathname: string): { route: AppRoute; canonical: boolean } {
  const cleaned = pathname.replace(/\/+$/, "") || "/";
  if (cleaned === "/") {
    return {
      route: { section: "overview", subtab: "" },
      canonical: pathname === "/",
    };
  }

  const parts = cleaned.split("/").filter(Boolean);
  const rawSection = parts[0]?.toLowerCase() ?? "";
  if (!VALID_SECTIONS.has(rawSection)) {
    return {
      route: { section: "overview", subtab: "" },
      canonical: false,
    };
  }

  const section = rawSection as NavSection;
  const allowedSubtabs = SECTION_SUBTABS[section];
  if (allowedSubtabs.length === 0) {
    return {
      route: { section, subtab: "" },
      canonical: parts.length === 1 && cleaned === `/${section}`,
    };
  }

  const rawSubtab = parts[1]?.toLowerCase() ?? "";
  if (rawSubtab && allowedSubtabs.includes(rawSubtab)) {
    return {
      route: { section, subtab: rawSubtab },
      canonical: parts.length === 2 && pathname === `/${section}/${rawSubtab}`,
    };
  }

  return {
    route: { section, subtab: DEFAULT_SUBTABS[section] },
    canonical: false,
  };
}

export function buildRoutePath(section: NavSection, subtab?: string): string {
  if (section === "overview") {
    return "/";
  }
  const allowed = SECTION_SUBTABS[section];
  const resolved = subtab && allowed.includes(subtab) ? subtab : DEFAULT_SUBTABS[section];
  return resolved ? `/${section}/${resolved}` : `/${section}`;
}

export function useAppRoute() {
  const [route, setRoute] = useState<AppRoute>(() => {
    if (typeof window === "undefined") {
      return { section: "overview", subtab: "" };
    }
    const { route: parsed, canonical } = parseRoute(window.location.pathname);
    if (!canonical) {
      window.history.replaceState(null, "", buildRoutePath(parsed.section, parsed.subtab));
    }
    return parsed;
  });

  const [lastSubtabs, setLastSubtabs] = useState<Record<NavSection, string>>(() => ({
    ...DEFAULT_SUBTABS,
    [route.section]: route.subtab || DEFAULT_SUBTABS[route.section],
  }));

  useEffect(() => {
    if (typeof window === "undefined") return;
    const onPopState = () => {
      const { route: parsed, canonical } = parseRoute(window.location.pathname);
      if (!canonical) {
        window.history.replaceState(null, "", buildRoutePath(parsed.section, parsed.subtab));
      }
      setRoute(parsed);
      setLastSubtabs((prev) => ({
        ...prev,
        [parsed.section]: parsed.subtab || prev[parsed.section],
      }));
    };
    window.addEventListener("popstate", onPopState);
    return () => window.removeEventListener("popstate", onPopState);
  }, []);

  const navigate = useCallback(
    (nextSection: NavSection, nextSubtab?: string) => {
      const resolvedSubtab =
        nextSection === "overview"
          ? ""
          : nextSubtab && SECTION_SUBTABS[nextSection].includes(nextSubtab)
            ? nextSubtab
            : lastSubtabs[nextSection] || DEFAULT_SUBTABS[nextSection];
      const nextPath = buildRoutePath(nextSection, resolvedSubtab);
      if (typeof window !== "undefined" && window.location.pathname !== nextPath) {
        window.history.pushState(null, "", nextPath);
      }
      setRoute({ section: nextSection, subtab: resolvedSubtab });
      if (resolvedSubtab) {
        setLastSubtabs((prev) => ({ ...prev, [nextSection]: resolvedSubtab }));
      }
    },
    [lastSubtabs]
  );

  return {
    section: route.section,
    subtab: route.subtab,
    subtabs: lastSubtabs,
    navigate,
  };
}

export function useBeforeUnload(dirty: boolean) {
  useEffect(() => {
    if (!dirty || typeof window === "undefined") return;
    const handler = (e: BeforeUnloadEvent) => {
      e.preventDefault();
      e.returnValue = "";
    };
    window.addEventListener("beforeunload", handler);
    return () => window.removeEventListener("beforeunload", handler);
  }, [dirty]);
}
