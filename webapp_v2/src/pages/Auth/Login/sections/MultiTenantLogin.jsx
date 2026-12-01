import { useState } from 'react'
import { Anchor, Box, Group, Stack, Text, Title } from '@mantine/core'
import Alert from '@/components/Alert'
import Button from '@/components/Button'
import TextInput from '@/components/TextInput'
import classes from '../Login.module.css'
import { toHoopOrigin } from '../hoopOrigin'

const DEMO_URL = 'https://hoop.dev/meet'

function OwnHoopUrl() {
  const [open, setOpen] = useState(false)
  const [value, setValue] = useState('')
  const [error, setError] = useState(null)

  if (!open) {
    return (
      <Box>
        <Anchor
          component="button"
          type="button"
          size="sm"
          className={classes.touchLink}
          onClick={() => setOpen(true)}
        >
          Have your own Hoop URL?
        </Anchor>
      </Box>
    )
  }

  const handleSubmit = (e) => {
    e.preventDefault()
    const origin = toHoopOrigin(value)
    if (!origin) {
      setError('Enter your Hoop URL, as hoop.example.com.')
      return
    }
    window.location.assign(origin)
  }

  return (
    <form onSubmit={handleSubmit} noValidate>
      <TextInput
        label="Your Hoop URL"
        description="The address your company uses for Hoop."
        placeholder="hoop.example.com"
        value={value}
        onChange={(e) => {
          setValue(e.target.value)
          setError(null)
        }}
        error={error}
        autoFocus
        inputMode="url"
        autoComplete="url"
        inputContainer={(input) => (
          <Group gap="xs" wrap="nowrap">
            <Box flex={1}>{input}</Box>
            <Button type="submit" variant="field">
              Open
            </Button>
          </Group>
        )}
      />
    </form>
  )
}

// The login of the multi-tenant gateway (use.hoop.dev), where people from
// hoop.dev land. Log in and sign up both go to the IdP; the page adds the
// way to a company's own Hoop and the way to a demo. Sign up exists only on
// OIDC: a SAML gateway gets no Create an account.
//
// The actions come first in the document, so keyboard and screen readers
// reach them first. The CSS puts the brand panel on the left from tablet up
// and under the actions on phones.
function MultiTenantLogin({ error, loginLoading, signupLoading, canSignup, onLogin, onSignup }) {
  return (
    <Box className={classes.shell}>
      <Box component="main" className={classes.main}>
        <Stack gap="xl" className={classes.actions}>
          <Box
            component="img"
            src="/images/hoop-branding/SVG/hoop-symbol_black.svg"
            alt="hoop.dev"
            w={40}
            display="block"
            hiddenFrom="sm"
          />
          <Stack gap="sm">
            <Title order={1}>Log in to Hoop</Title>
            <Text size="md" c="dimmed">
              {canSignup ? 'Use your Hoop account, or create one.' : 'Use your Hoop account.'}
            </Text>
          </Stack>

          {error && <Alert color="red">{error}</Alert>}

          <Stack gap="sm">
            <Button fullWidth onClick={onLogin} loading={loginLoading}>
              Log in
            </Button>
            {canSignup && (
              <Button fullWidth variant="default" onClick={onSignup} loading={signupLoading}>
                Create an account
              </Button>
            )}
          </Stack>

          <OwnHoopUrl />
        </Stack>
      </Box>

      <Box component="aside" className={classes.panel}>
        <Box
          component="img"
          src="/images/hoop-branding/SVG/hoop-symbol_white.svg"
          alt="hoop.dev"
          w={40}
          display="block"
          visibleFrom="sm"
        />
        <Stack gap="md">
          <Text className={classes.headline}>
            Access to databases, servers and Kubernetes, with Guardrails and Live Data Masking on
            every Session.
          </Text>
          <Text size="sm" className={classes.navyDimmed}>
            Want a walkthrough first?{' '}
            <Anchor href={DEMO_URL} size="sm" className={`${classes.navyLink} ${classes.touchLink}`}>
              Book a demo
            </Anchor>
          </Text>
        </Stack>
      </Box>
    </Box>
  )
}

export default MultiTenantLogin
