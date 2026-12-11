import { ArrowUpRight } from 'lucide-react';
import Button from '@/components/Button';

// A link out to the docs, drawn as a secondary button so it shares the app's
// button shape and motion (theme).
function DocsBtnCallOut({ text, href }) {
  return (
    <Button
      size="sm"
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
