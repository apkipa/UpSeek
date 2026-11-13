// @vitest-environment happy-dom
import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import { defineComponent, ref } from 'vue'
import { Input } from './components/ui/input'
import { NativeSelect } from './components/ui/native-select'
import { Textarea } from './components/ui/textarea'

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
