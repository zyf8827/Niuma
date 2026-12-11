import { useEffect, useState } from 'react';

// Where the compact layout of `styles/app.css` starts: labels leave the top bar and the pages
// switch to their phone layout. It is every width up to 767px, and a phone turned sideways,
// which is wider than that but shorter than any tablet and has no hover pointer, so that
// turning a phone does not swap the layout.
export const COMPACT_LAYOUT_QUERY =
  '(max-width: 767px), (max-width: 959px) and (max-height: 500px) and (pointer: coarse)';

// True while the viewport matches the query. The first render already knows the answer, so a
// narrow window never paints the wide layout first.
export function useMediaQuery(query: string) {
  const [matches, setMatches] = useState(() => window.matchMedia(query).matches);

  useEffect(() => {
    const media = window.matchMedia(query);
    const onChange = (event: MediaQueryListEvent) => setMatches(event.matches);
    setMatches(media.matches);
    media.addEventListener('change', onChange);
    return () => media.removeEventListener('change', onChange);
  }, [query]);

  return matches;
}
