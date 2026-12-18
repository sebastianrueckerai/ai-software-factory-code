// dom.js finds the elements the console's pages always hold. A page that lacks one is
// a defect of the page, so the script stops with an error that names the selector.

/**
 * @param {string} selector
 * @param {ParentNode} [root]
 * @returns {HTMLElement}
 */
function must(selector, root = document) {
  const el = root.querySelector(selector);
  if (!el) throw new Error("the page holds no " + selector);
  return el;
}

/**
 * mustBe is must for an element of a concrete type, tested at run time.
 * @template {Element} T
 * @param {new () => T} type
 * @param {string} selector
 * @param {ParentNode} [root]
 * @returns {T}
 */
function mustBe(type, selector, root = document) {
  const el = root.querySelector(selector);
  if (!(el instanceof type)) throw new Error("the page holds no " + type.name + " at " + selector);
  return el;
}

/**
 * The element an event came from, null for a target that is no element.
 * @param {Event} e
 * @returns {Element | null}
 */
function targetOf(e) {
  return e.target instanceof Element ? e.target : null;
}

/**
 * The form control an event came from, null for another target.
 * @param {Event} e
 * @returns {Field | null}
 */
function fieldOf(e) {
  const t = e.target;
  return t instanceof HTMLInputElement ||
    t instanceof HTMLSelectElement ||
    t instanceof HTMLTextAreaElement
    ? t
    : null;
}

/**
 * A data attribute the page's markup always sets on el.
 * @param {HTMLElement} el
 * @param {string} key
 * @returns {string}
 */
function dataOf(el, key) {
  const v = el.dataset[key];
  if (v === undefined) throw new Error("the element holds no data-" + key);
  return v;
}

/**
 * An attribute the page's markup always sets on el.
 * @param {Element} el
 * @param {string} name
 * @returns {string}
 */
function attrOf(el, name) {
  const v = el.getAttribute(name);
  if (v === null) throw new Error("the element holds no " + name);
  return v;
}

/** The text the human has selected on the page, "" for none. */
function selectedText() {
  return getSelection()?.toString() ?? "";
}
