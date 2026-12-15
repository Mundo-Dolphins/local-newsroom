/**
 * App state that outlives a view (issue #176).
 *
 * Three buckets, with deliberately different lifetimes:
 *
 *   state   — in-memory, for the session: the last info payload, the runs
 *             list, the run a view is watching. A reload refetches it.
 *   drafts  — sessionStorage: an unsaved new-run form survives navigation and
 *             a reload of the tab, and disappears when the tab closes.
 *   prefs   — localStorage: the conveniences an operator would be annoyed to
 *             lose (last profile, last recipe, theme). They are conveniences:
 *             all real state lives in the workspace, never here.
 *
 * Both storages are injectable, so the module is testable in Node.
 */

/** In-memory memory cache of the last successful payloads. */
export function createState() {
  const values = new Map();
  return {
    get(key) {
      return values.get(key);
    },
    set(key, value) {
      values.set(key, value);
      return value;
    },
    /** Return the cached value if present, otherwise load it and cache it. */
    async once(key, load) {
      if (values.has(key)) return values.get(key);
      const value = await load();
      values.set(key, value);
      return value;
    },
    /** Forget one key (or everything), so the next read refetches. */
    invalidate(key) {
      if (key === undefined) values.clear();
      else values.delete(key);
    },
  };
}

/** A storage bucket backed by a Web Storage implementation. */
export function bucket(storage, prefix) {
  const key = (name) => prefix + name;
  const available = () => {
    try {
      return Boolean(storage) && typeof storage.getItem === "function";
    } catch {
      return false;
    }
  };
  return {
    get(name, fallback = null) {
      if (!available()) return fallback;
      let raw;
      try {
        raw = storage.getItem(key(name));
      } catch {
        return fallback; // Safari private mode and friends throw on read too
      }
      if (raw === null) return fallback;
      try {
        return JSON.parse(raw);
      } catch {
        return fallback;
      }
    },
    set(name, value) {
      if (!available()) return false;
      try {
        storage.setItem(key(name), JSON.stringify(value));
        return true;
      } catch {
        return false; // a full or blocked storage must never break the app
      }
    },
    remove(name) {
      if (!available()) return;
      try {
        storage.removeItem(key(name));
      } catch {
        // nothing to do: the value is gone from our point of view anyway
      }
    },
  };
}

/**
 * Create the store. `env` supplies the two Web Storage implementations; a
 * missing one degrades to no persistence rather than throwing (private mode,
 * disabled cookies).
 */
export function createStore({ storage, session } = {}) {
  const read = (fn) => {
    try {
      return fn();
    } catch {
      return null;
    }
  };
  return {
    state: createState(),
    prefs: bucket(read(() => storage), "newsroom.prefs."),
    drafts: bucket(read(() => session), "newsroom.draft."),
  };
}

/** The preference keys the app uses, in one place so tests can assert them. */
export const Prefs = {
  theme: "theme",
  profile: "last-profile",
  recipe: "last-recipe",
};

/** The draft key of a form, so two forms do not overwrite each other. */
export function draftKey(name) {
  return "form." + name;
}