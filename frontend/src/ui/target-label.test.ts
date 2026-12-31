import { describe, expect, it } from 'vitest'
import { classifyTargetTier, describeTarget, targetTierBadgeTone } from './target-label'

describe('target-label (nocx-zdme4.4)', () => {
  it('classifies empty or whitespace host as LOCAL', () => {
    expect(classifyTargetTier(undefined)).toBe('local')
    expect(classifyTargetTier('')).toBe('local')
    expect(classifyTargetTier('   ')).toBe('local')
    expect(describeTarget('')).toEqual({
      tier: 'local',
      badge: 'LOCAL',
      host: '',
      text: 'LOCAL',
    })
  })

  it('classifies explicit prod/prd/production tokens as PROD', () => {
    expect(classifyTargetTier('prod-eu-1')).toBe('prod')
    expect(classifyTargetTier('ops@api.production.example.com:22')).toBe('prod')
    expect(classifyTargetTier('deploy@eu_prd_02')).toBe('prod')
    expect(describeTarget('prod-eu-1')).toEqual({
      tier: 'prod',
      badge: 'PROD',
      host: 'prod-eu-1',
      text: 'PROD · prod-eu-1',
    })
    expect(targetTierBadgeTone('prod')).toBe('warning')
  })

  it('classifies explicit stage/stg/staging tokens as STAGE', () => {
    expect(classifyTargetTier('stage')).toBe('stage')
    expect(classifyTargetTier('dev@web-staging.internal')).toBe('stage')
    expect(classifyTargetTier('stg.example.com')).toBe('stage')
    expect(describeTarget('stage')).toEqual({
      tier: 'stage',
      badge: 'STAGE',
      host: 'stage',
      text: 'STAGE · stage',
    })
    expect(targetTierBadgeTone('stage')).toBe('info')
  })

  it('labels unrecognized remote hosts as SSH without guessing prod or stage', () => {
    expect(classifyTargetTier('dev@vm-agents')).toBe('ssh')
    expect(classifyTargetTier('build-02')).toBe('ssh')
    expect(classifyTargetTier('producer-01')).toBe('ssh')
    expect(describeTarget('dev@vm-agents')).toEqual({
      tier: 'ssh',
      badge: 'SSH',
      host: 'dev@vm-agents',
      text: 'SSH · dev@vm-agents',
    })
    expect(targetTierBadgeTone('ssh')).toBe('info')
  })

  it('ignores prod/stage words in the username when classifying the host', () => {
    expect(classifyTargetTier('prod@build-02')).toBe('ssh')
    expect(classifyTargetTier('staging@devbox')).toBe('ssh')
  })
})
