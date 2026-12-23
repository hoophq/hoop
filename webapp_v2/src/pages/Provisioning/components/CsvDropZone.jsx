import { useState } from 'react'
import { FileButton, Paper, Stack, Text } from '@mantine/core'
import Button from '@/components/Button'
import { showSnackbar } from '@/utils/snackbar'
import { readCsv } from '../csv'

const isCsv = (file) => file.name.toLowerCase().endsWith('.csv') || file.type === 'text/csv'

export default function CsvDropZone({ columns, hint, onRows }) {
  const [over, setOver] = useState(false)
  const [reading, setReading] = useState(false)

  const read = async (file) => {
    if (!file) return
    if (!isCsv(file)) {
      showSnackbar({ level: 'error', text: `"${file.name}" is not a CSV file.` })
      return
    }
    setReading(true)
    try {
      const rows = await readCsv(file)
      if (rows.length) onRows(rows, file.name)
      else showSnackbar({ level: 'error', text: `"${file.name}" has no rows.` })
    } catch (err) {
      showSnackbar({ level: 'error', text: `Failed to read "${file.name}".`, description: err.message })
    } finally {
      setReading(false)
    }
  }

  return (
    <Paper
      withBorder
      variant={over ? 'info' : 'subtle'}
      p="xl"
      onDragOver={(e) => {
        e.preventDefault()
        setOver(true)
      }}
      onDragLeave={() => setOver(false)}
      onDrop={(e) => {
        e.preventDefault()
        setOver(false)
        read(e.dataTransfer.files[0])
      }}
    >
      <Stack align="center" gap="sm">
        <Text fw={600}>Drop a CSV file here</Text>
        <Text size="sm" c="dimmed" ta="center">{`Columns: ${columns.join(', ')}`}</Text>
        {hint && (
          <Text size="sm" c="dimmed" ta="center">
            {hint}
          </Text>
        )}
        <FileButton accept=".csv,text/csv" onChange={read}>
          {(props) => (
            <Button {...props} variant="secondary" loading={reading}>
              Choose file
            </Button>
          )}
        </FileButton>
      </Stack>
    </Paper>
  )
}
