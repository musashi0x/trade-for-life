import {
  notificationPermission,
  requestNotificationPermission,
  type NotificationPermissionState,
} from './delivery';

/**
 * Notification permission is browser state, not React state, so it is read through an
 * external store. `getServerSnapshot` returns `'default'` so SSR and the first client
 * render agree, and the real value is picked up on the client's first read.
 */
class PermissionStore {
  private snapshot: NotificationPermissionState | null = null;
  private listeners = new Set<() => void>();

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  };

  getSnapshot = (): NotificationPermissionState => {
    if (this.snapshot === null) {
      this.snapshot = typeof window === 'undefined' ? 'default' : notificationPermission();
    }
    return this.snapshot;
  };

  getServerSnapshot = (): NotificationPermissionState => 'default';

  async request(): Promise<NotificationPermissionState> {
    const result = await requestNotificationPermission();
    if (result !== this.snapshot) {
      this.snapshot = result;
      for (const listener of this.listeners) listener();
    }
    return result;
  }
}

export const permissionStore = new PermissionStore();
