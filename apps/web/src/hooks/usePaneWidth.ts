'use client';

import { useCallback, useEffect, useLayoutEffect, useRef, useSyncExternalStore } from 'react';
import {
  PANE_WIDTH_STEP,
  clampPaneWidth,
  paneWidthStore,
  type PaneSpec,
} from '@/lib/layout';

export interface PaneWidthOptions {
  pane: PaneSpec;
  /**
   * The pane on the other side of the flexible middle column, if there is one. Its width is
   * subtracted from the room this pane may claim.
   */
  sibling?: PaneSpec;
  /** The grid both panes are tracks of. Shared, so every pane hook measures the same box. */
  containerRef: React.RefObject<HTMLDivElement | null>;
}

export interface PaneWidth {
  /** Attach to the drag handle on the pane's `edge` side. */
  separatorProps: React.ComponentPropsWithoutRef<'div'>;
  /** The width the user chose, before any container clamp. Not updated mid-drag. */
  width: number;
}

/**
 * Drag-to-resize for one side pane of the workstation grid.
 *
 * The live width is written straight to a CSS custom property rather than held in React
 * state: pointermove fires per frame, and re-rendering the result list (hundreds of rows) on
 * every one of them makes the drag stutter on exactly the wide screens people resize on. The
 * store is written once, on release.
 */
export function usePaneWidth({ pane, sibling, containerRef }: PaneWidthOptions): PaneWidth {
  const store = paneWidthStore(pane);
  const siblingStore = sibling ? paneWidthStore(sibling) : null;

  const width = useSyncExternalStore(store.subscribe, store.getSnapshot, store.getServerSnapshot);

  /** Live width during a drag; between drags it tracks the store. */
  const draggedRef = useRef(pane.defaultWidth);

  const apply = useCallback(
    (px: number): number => {
      const container = containerRef.current;
      const next = clampPaneWidth(
        pane,
        px,
        container?.getBoundingClientRect().width,
        siblingStore?.getSnapshot() ?? 0,
      );
      draggedRef.current = next;
      container?.style.setProperty(pane.cssVariable, `${next}px`);
      return next;
    },
    [containerRef, pane, siblingStore],
  );

  // Layout effect, not effect: the stored width has to be on the element before the browser
  // paints, otherwise every load flashes the default width and then snaps. It writes to the
  // DOM rather than to state, so there is no render cascade to avoid here.
  useLayoutEffect(() => {
    apply(width);
  }, [apply, width]);

  // Narrowing the window re-clamps what is painted. The stored width is deliberately left
  // alone, so widening again restores the size the user actually picked.
  useEffect(() => {
    const onResize = () => apply(draggedRef.current);
    window.addEventListener('resize', onResize);
    return () => window.removeEventListener('resize', onResize);
  }, [apply]);

  /** Pointer position → pane width, which depends on which side the separator is on. */
  const widthFromPointer = useCallback(
    (clientX: number, rect: DOMRect): number =>
      pane.edge === 'left' ? rect.right - clientX : clientX - rect.left,
    [pane.edge],
  );

  const onPointerDown = useCallback(
    (event: React.PointerEvent<HTMLDivElement>) => {
      // Left button / primary contact only, so a right-click on the handle still opens the
      // context menu instead of starting a drag that never ends.
      if (event.button !== 0) return;
      event.preventDefault();

      const handle = event.currentTarget;
      handle.setPointerCapture(event.pointerId);

      const previousCursor = document.body.style.cursor;
      const previousSelect = document.body.style.userSelect;
      document.body.style.cursor = 'col-resize';
      document.body.style.userSelect = 'none';

      const onMove = (move: PointerEvent) => {
        const rect = containerRef.current?.getBoundingClientRect();
        if (!rect) return;
        apply(widthFromPointer(move.clientX, rect));
      };

      const onUp = () => {
        handle.removeEventListener('pointermove', onMove);
        handle.removeEventListener('pointerup', onUp);
        handle.removeEventListener('pointercancel', onUp);
        document.body.style.cursor = previousCursor;
        document.body.style.userSelect = previousSelect;
        store.set(draggedRef.current);
      };

      // Listeners live on the captured handle, not on window: pointer capture routes every
      // subsequent event here, including ones outside the viewport.
      handle.addEventListener('pointermove', onMove);
      handle.addEventListener('pointerup', onUp);
      handle.addEventListener('pointercancel', onUp);
    },
    [apply, containerRef, store, widthFromPointer],
  );

  const onKeyDown = useCallback(
    (event: React.KeyboardEvent<HTMLDivElement>) => {
      // The arrow keys move the separator, not the pane, so which direction grows depends on
      // the side the separator sits on.
      const grow = pane.edge === 'left' ? -1 : 1;

      let next: number | null = null;
      if (event.key === 'ArrowLeft') next = draggedRef.current + PANE_WIDTH_STEP * grow * -1;
      else if (event.key === 'ArrowRight') next = draggedRef.current + PANE_WIDTH_STEP * grow;
      else if (event.key === 'Home') next = pane.max;
      else if (event.key === 'End') next = pane.min;

      if (next === null) return;
      event.preventDefault();
      store.set(apply(next));
    },
    [apply, pane.edge, pane.max, pane.min, store],
  );

  const onDoubleClick = useCallback(() => {
    store.set(apply(pane.defaultWidth));
  }, [apply, pane.defaultWidth, store]);

  return {
    width,
    separatorProps: {
      role: 'separator',
      'aria-orientation': 'vertical',
      'aria-label': pane.label,
      'aria-valuenow': width,
      'aria-valuemin': pane.min,
      'aria-valuemax': pane.max,
      tabIndex: 0,
      title: `${width}px — drag, arrow keys, or double-click to reset`,
      // The server cannot know the stored width, so the first client render legitimately
      // disagrees with the SSR markup on the value attributes.
      suppressHydrationWarning: true,
      onPointerDown,
      onKeyDown,
      onDoubleClick,
    },
  };
}
