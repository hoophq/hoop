import { Link } from 'react-router-dom'
import Button from '@/components/Button'
import EmptyState from '@/layout/EmptyState'

// A catalog type outside REACT_SETUP_SUBTYPES.
export default function UnsupportedResource() {
  return (
    <EmptyState
      title="This Resource type cannot be set up"
      description="Choose another Resource type."
      action={
        <Button component={Link} to="/resource-catalog" replace>
          Choose another type
        </Button>
      }
    />
  )
}
