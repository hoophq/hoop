import { ArrowUpRight } from 'lucide-react';
import Button from '@/components/Button';

// A link out to the docs, drawn as a secondary button so it shares the app's
// button shape and motion (theme). `sm` by default; `md` where it sits beside
// a default-size action, as in FeatureEmptyState, so both share one height.
function DocsBtnCallOut({ text, href, size = 'sm' }) {
  return (
    <Button
      size={size}
      component="a"
      href={href}
      target="_blank"
      rel="noopener noreferrer"
      variant="secondary"
      leftSection={<ArrowUpRight size={16} aria-hidden="true" />}
    >
      {text}
    </Button>
  );
}

export default DocsBtnCallOut;
