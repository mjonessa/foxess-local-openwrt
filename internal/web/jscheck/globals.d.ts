declare global {
  // htmx 4 is a vendored global script (internal/web/vendor.txt), not a module.
  var htmx: any;
  interface Event {
    detail: any;
  }
  interface Element {
    dataset: DOMStringMap;
    style: CSSStyleDeclaration;
    hidden: boolean;
    checked: boolean;
    disabled: boolean;
  }
  interface EventTarget {
    id: string;
    name: string;
    value: string;
    checked: boolean;
    source: any;
    closest(sel: string): Element | null;
    querySelector(sel: string): Element | null;
    matches(sel: string): boolean;
    requestSubmit(): void;
  }
  interface HTMLElement {
    _resolve?: (value: boolean) => void;
    returnValue?: string;
    showModal(): void;
    close(): void;
    select(): void;
  }
}
export {};
