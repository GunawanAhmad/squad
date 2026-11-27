import { ref, watch, type Ref, type WatchSource } from 'vue';

// Follow new messages only while the reader is at the bottom. Scrolled up to
// read, they stay put and a "new messages" pill appears instead of being
// yanked down on every streamed token.
export function useStickyScroll(el: Ref<HTMLElement | null>, source: WatchSource) {
  const atBottom = ref(true);
  const unseen = ref(false);

  function onScroll() {
    const e = el.value;
    if (!e) return;
    atBottom.value = e.scrollHeight - e.scrollTop - e.clientHeight < 80;
    if (atBottom.value) unseen.value = false;
  }

  function toBottom() {
    if (el.value) el.value.scrollTop = el.value.scrollHeight;
    atBottom.value = true;
    unseen.value = false;
  }

  watch(source, () => {
    if (atBottom.value) toBottom();
    else unseen.value = true;
  }, { deep: true, flush: 'post' });

  return { unseen, onScroll, toBottom };
}
