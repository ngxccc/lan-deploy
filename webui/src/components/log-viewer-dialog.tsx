import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/index";

interface LogViewerDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title: string;
  description: string;
  content: string;
}

export function LogViewerDialog({
  open,
  onOpenChange,
  title,
  description,
  content,
}: LogViewerDialogProps) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-w-3xl">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        <pre className="max-h-[60vh] overflow-auto rounded-md border border-border bg-black/90 p-3 font-mono text-xs text-zinc-200 whitespace-pre-wrap">
          {content}
        </pre>
      </DialogContent>
    </Dialog>
  );
}
