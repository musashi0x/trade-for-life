/// <reference types="react/canary" />
import { ViewTransition } from 'react';

/**
 * Route-change cross-fade.
 *
 * A template, unlike a layout, remounts on every navigation between routes, so the outgoing
 * page's boundary exits while the incoming one enters. Both carry the name `page`, which pairs
 * them into one shared transition: the browser cross-fades the old snapshot into the new one.
 *
 * `default="none"` keeps every other transition inside a page still: search-param changes (the
 * /signals tabs, the /paper symbol) and Suspense reveals do not remount the template and must
 * not fade the whole screen. Needs `experimental.viewTransition` in next.config.ts.
 *
 * The wrapper repeats the app shell's flex sizing so pages that fill the viewport keep doing so.
 */
export default function Template({ children }: { children: React.ReactNode }) {
  return (
    <ViewTransition name="page" share="auto" enter="auto" exit="auto" default="none">
      <div className="flex h-full min-h-0 flex-1 flex-col">{children}</div>
    </ViewTransition>
  );
}
