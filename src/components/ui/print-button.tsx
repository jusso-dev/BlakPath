'use client';

import { Printer } from 'lucide-react';
import { Button } from '@/components/ui/button';

/**
 * Plain client trigger for the browser print dialog. Hidden in printed output.
 */
export function PrintButton({ label = 'Print' }: { label?: string }) {
  return (
    <Button
      type="button"
      variant="outline"
      size="sm"
      className="print:hidden"
      onClick={() => window.print()}
    >
      <Printer className="size-4" aria-hidden="true" />
      {label}
    </Button>
  );
}
