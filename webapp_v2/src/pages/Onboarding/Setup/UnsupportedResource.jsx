import { Link } from 'react-router-dom'
import Button from '@/components/Button'
import EmptyState from '@/layout/EmptyState'
import OnboardingLayout from '@/layout/OnboardingLayout'

// A catalog type outside REACT_SETUP_SUBTYPES: the CLJS onboarding wizard takes no ?type=, so it cannot open it.
export default function UnsupportedResource() {
  return (
    <OnboardingLayout>
      <EmptyState
        title="This Resource type cannot be set up during onboarding"
        description="Choose another Resource type."
        action={
          <Button component={Link} to="/onboarding/setup" replace>
            Choose another type
          </Button>
        }
      />
    </OnboardingLayout>
  )
}
