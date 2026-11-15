// @vitest-environment happy-dom
import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import { defineComponent, ref } from 'vue'
import { Input } from './components/ui/input'
import { NativeSelect } from './components/ui/native-select'
import { Textarea } from './components/ui/textarea'
import PageHeader from './components/PageHeader.vue'
import RefreshButton from './components/RefreshButton.vue'
import SegmentedBar from './components/SegmentedBar.vue'
import SegmentedItem from './components/SegmentedItem.vue'

describe('form primitives synchronous v-model', () => {
  it('updates v-model before native @input/@change handlers run', async () => {
    let seenInput = ''
    let seenSelect: number | string = 0
    let seenText = ''

    const Harness = defineComponent({
      components: { Input, NativeSelect, Textarea },
      setup() {
        const text = ref('old')
        const choice = ref(1)
        const body = ref('init')
        return {
          text,
          choice,
          body,
          onInput: () => { seenInput = text.value },
          onChange: () => { seenSelect = choice.value },
          onBodyInput: () => { seenText = body.value },
        }
      },
      template: `
        <div>
          <Input v-model="text" @input="onInput" />
          <NativeSelect v-model="choice" @change="onChange">
            <option :value="1">One</option>
            <option :value="2">Two</option>
          </NativeSelect>
          <Textarea v-model="body" @input="onBodyInput" />
        </div>
      `,
    })

    const wrapper = mount(Harness)
    await wrapper.find('input').setValue('updated')
    expect(seenInput).toBe('updated')

    await wrapper.find('select').setValue('2')
    expect(seenSelect).toBe(2)

    await wrapper.find('textarea').setValue('next body')
    expect(seenText).toBe('next body')
    wrapper.unmount()
  })
})

describe('unified UI primitives', () => {
  it('renders PageHeader with semantic h1 title', () => {
    const wrapper = mount(PageHeader, {
      props: { title: '归档库', subtitle: '测试副标题', titleId: 'lib-h1' },
    })
    const h1 = wrapper.get('h1#lib-h1')
    expect(h1.text()).toBe('归档库')
    expect(wrapper.text()).toContain('测试副标题')
    wrapper.unmount()
  })

  it('unifies RefreshButton aria attributes and spin state across icon and inline modes', async () => {
    const wrapper = mount(RefreshButton, {
      props: { spinning: false, label: '刷新任务列表' },
    })
    const btn = wrapper.get('button')
    expect(btn.attributes('aria-label')).toBe('刷新任务列表')
    expect(btn.attributes('aria-busy')).toBe('false')

    await btn.trigger('click')
    expect(wrapper.emitted('click')?.length).toBe(1)

    await wrapper.setProps({ spinning: true })
    expect(btn.attributes('aria-label')).toBe('正在刷新')
    expect(btn.attributes('aria-busy')).toBe('true')
    expect(wrapper.get('svg').classes()).toContain('text-brand')

    await wrapper.setProps({ inline: true, spinning: false })
    expect(btn.text()).toBe('刷新')
    wrapper.unmount()
  })

  it('tracks active state and aria-pressed on SegmentedItem', async () => {
    const Harness = defineComponent({
      components: { SegmentedBar, SegmentedItem },
      setup() {
        const active = ref<'a' | 'b'>('a')
        return { active }
      },
      template: `
        <SegmentedBar>
          <SegmentedItem :active="active === 'a'" @click="active = 'a'">选项A</SegmentedItem>
          <SegmentedItem :active="active === 'b'" @click="active = 'b'">选项B</SegmentedItem>
        </SegmentedBar>
      `,
    })
    const wrapper = mount(Harness)
    const items = wrapper.findAll('button')
    expect(items[0].attributes('aria-pressed')).toBe('true')
    expect(items[1].attributes('aria-pressed')).toBe('false')

    await items[1].trigger('click')
    expect(items[0].attributes('aria-pressed')).toBe('false')
    expect(items[1].attributes('aria-pressed')).toBe('true')
    wrapper.unmount()
  })
})
