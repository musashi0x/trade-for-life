import type { Alert } from '@/types';
import { alertScope, describeAlert } from './alertEngine';

export type NotificationPermissionState = 'default' | 'granted' | 'denied' | 'unsupported';

export function notificationPermission(): NotificationPermissionState {
  if (typeof window === 'undefined' || !('Notification' in window)) return 'unsupported';
  return Notification.permission as NotificationPermissionState;
}

/**
 * Requests notification permission. Callers must only invoke this from a user gesture —
 * a prompt on page load is hostile and browsers increasingly refuse it outright.
 */
export async function requestNotificationPermission(): Promise<NotificationPermissionState> {
  if (typeof window === 'undefined' || !('Notification' in window)) return 'unsupported';
  if (Notification.permission !== 'default') {
    return Notification.permission as NotificationPermissionState;
  }
  try {
    return (await Notification.requestPermission()) as NotificationPermissionState;
  } catch {
    return 'denied';
  }
}

export interface DeliveryResult {
  inApp: boolean;
  notification: boolean;
  notificationError?: string;
}

export interface DeliveryChannels {
  /** Always invoked: the in-app toast and feed entry are the baseline channel. */
  showInApp: (alert: Alert) => void;
  postNotification?: (alert: Alert) => void;
}

/**
 * Delivers one alert across the visual channels.
 *
 * There is deliberately no audio channel. Delivery is tiered and failure-isolated: a
 * notification error can never prevent the in-app message, which is the channel that
 * always works.
 */
export function deliverAlert(
  alert: Alert,
  channels: DeliveryChannels,
  permission: NotificationPermissionState = notificationPermission(),
): DeliveryResult {
  const result: DeliveryResult = { inApp: false, notification: false };

  try {
    channels.showInApp(alert);
    result.inApp = true;
  } catch {
    // Nothing else to fall back to; the alert is still recorded by the caller.
  }

  if (permission === 'granted' && channels.postNotification) {
    try {
      channels.postNotification(alert);
      result.notification = true;
    } catch (error) {
      result.notificationError = error instanceof Error ? error.message : 'notification failed';
    }
  }

  return result;
}

/** Builds the browser Notification for an alert. Separated so it can be tested. */
export function notificationPayload(alert: Alert): { title: string; options: NotificationOptions } {
  return {
    title: alert.symbol,
    options: {
      // `describeAlert` already names every timeframe the alert covers.
      body: describeAlert(alert),
      // Collapse repeat notifications for the same symbol/scope/type.
      tag: `${alert.symbol}-${alertScope(alert)}-${alert.type}`,
      silent: true,
    },
  };
}
