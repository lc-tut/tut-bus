import { TableCell, TableRow } from '@/components/ui/table'
import { DisplayBusInfo } from '@/lib/types/timetable'
import { formatOnDemandShuttle } from '@/lib/utils/timetable'

interface OnDemandShuttleRowProps {
  range: NonNullable<DisplayBusInfo['shuttleTimeRange']>
  // 複数の行き先が並ぶ一覧でだけ渡す
  destinationName?: string
}

/**
 * 増便の時間帯を控えめに知らせる、時刻表の中の1行
 */
export function OnDemandShuttleRow({ range, destinationName }: OnDemandShuttleRowProps) {
  return (
    <TableRow className="hover:bg-transparent">
      <TableCell colSpan={4} className="py-1 pl-4 md:pl-6 text-[11px] text-muted-foreground">
        {destinationName && `${destinationName}行き `}
        {formatOnDemandShuttle(range)}
      </TableCell>
    </TableRow>
  )
}
